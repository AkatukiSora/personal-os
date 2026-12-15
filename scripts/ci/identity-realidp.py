#!/usr/bin/env python3
"""Validate pinned identity supply evidence."""
from __future__ import annotations

import argparse
import base64
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path, PurePosixPath
from typing import Any
from urllib.parse import quote_from_bytes, urlencode
from urllib.request import Request, urlopen

from evidence import EvidenceError, strict_json_loads

# The only registries and repositories this script may fetch from; a pin must name one of them.
IMAGE_SOURCES = {
    "pocket-id": ("IDENTITY_POCKET_ID_IMAGE", "ghcr.io", "pocket-id/pocket-id"),
    "playwright": ("IDENTITY_PLAYWRIGHT_IMAGE", "mcr.microsoft.com", "playwright"),
}
NPM_VERSION_ENV = "IDENTITY_PLAYWRIGHT_NPM_VERSION"
NPM_PACKAGES = ("playwright", "playwright-core")
IMAGE_REFS = {name: re.compile(re.escape(f"{host}/{repository}") + r"@sha256:[0-9a-f]{64}") for name, (_, host, repository) in IMAGE_SOURCES.items()}
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
ALLOWED_LICENSES = frozenset({"Apache-2.0", "MIT", "BSD-2-Clause", "BSD-3-Clause", "ISC", "CC0-1.0"})
ALLOWED_LICENSES_CASEFOLD = frozenset(license.casefold() for license in ALLOWED_LICENSES)
LICENSE_OPERATORS = frozenset({"AND", "OR", "WITH", "(", ")"})
# SPDX license-list 3.29.0 identifiers; unknown values fail closed.
SPDX_LICENSE_IDS = frozenset("""
0BSD 3D-Slicer-1.0 AAL Abstyles AdaCore-doc Adobe-2006 Adobe-Display-PostScript Adobe-Glyph
Adobe-Utopia ADSL Advanced-Cryptics-Dictionary AFL-1.1 AFL-1.2 AFL-2.0 AFL-2.1 AFL-3.0
Afmparse AGPL-1.0 AGPL-1.0-only AGPL-1.0-or-later AGPL-3.0 AGPL-3.0-only AGPL-3.0-or-later Aladdin
ALGLIB-Documentation AMD-newlib AMDPLPA AML AML-glslang AMPAS ANTLR-PD ANTLR-PD-fallback
any-OSI any-OSI-perl-modules Apache-1.0 Apache-1.1 Apache-2.0 APAFML APL-1.0 App-s2p
APSL-1.0 APSL-1.1 APSL-1.2 APSL-2.0 Arphic-1999 Artistic-1.0 Artistic-1.0-cl8 Artistic-1.0-Perl
Artistic-2.0 Artistic-dist Aspell-RU ASWF-Digital-Assets-1.0 ASWF-Digital-Assets-1.1 atc-game Baekmuk Bahyph
Barr bcrypt-Solar-Designer Beerware Bitstream-Charter Bitstream-Vera BitTorrent-1.0 BitTorrent-1.1 blessing
BlueOak-1.0.0 Boehm-GC Boehm-GC-without-fee BOLA-1.1 Borceux Brian-Gladman-2-Clause Brian-Gladman-3-Clause Brian-Gladman-3-Clause-no-conversion
BSD-1-Clause BSD-2-Clause BSD-2-Clause-Darwin BSD-2-Clause-first-lines BSD-2-Clause-FreeBSD BSD-2-Clause-NetBSD BSD-2-Clause-Patent BSD-2-Clause-pkgconf-disclaimer
BSD-2-Clause-pos-unchanged BSD-2-Clause-Views BSD-3-Clause BSD-3-Clause-acpica BSD-3-Clause-Attribution BSD-3-Clause-Clear BSD-3-Clause-flex BSD-3-Clause-HP
BSD-3-Clause-LBNL BSD-3-Clause-Modification BSD-3-Clause-No-Military-License BSD-3-Clause-No-Nuclear-License BSD-3-Clause-No-Nuclear-License-2014 BSD-3-Clause-No-Nuclear-Warranty BSD-3-Clause-Open-MPI BSD-3-Clause-OpenWebUI
BSD-3-Clause-Sun BSD-3-Clause-Tso BSD-4-Clause BSD-4-Clause-Shortened BSD-4-Clause-UC BSD-4.3RENO BSD-4.3TAHOE BSD-Advertising-Acknowledgement
BSD-ask-to-endorse BSD-Attribution-HPND-disclaimer BSD-Inferno-Nettverk BSD-Mark-Modifications BSD-Protection BSD-Source-alt-GPL BSD-Source-beginning-file BSD-Source-Code
BSD-Source-Code-no-disclaimer BSD-Systemics BSD-Systemics-W3Works BSL-1.0 Buddy Bugroff BUSL-1.1 bzip2-1.0.5
bzip2-1.0.6 C-UDA-1.0 CAL-1.0 CAL-1.0-Combined-Work-Exception Caldera Caldera-no-preamble CAPEC-tou Catharon
CATOSL-1.1 CC-BY-1.0 CC-BY-2.0 CC-BY-2.5 CC-BY-2.5-AU CC-BY-3.0 CC-BY-3.0-AT CC-BY-3.0-AU
CC-BY-3.0-DE CC-BY-3.0-IGO CC-BY-3.0-NL CC-BY-3.0-US CC-BY-4.0 CC-BY-NC-1.0 CC-BY-NC-2.0 CC-BY-NC-2.5
CC-BY-NC-3.0 CC-BY-NC-3.0-DE CC-BY-NC-3.0-IGO CC-BY-NC-4.0 CC-BY-NC-ND-1.0 CC-BY-NC-ND-2.0 CC-BY-NC-ND-2.5 CC-BY-NC-ND-3.0
CC-BY-NC-ND-3.0-DE CC-BY-NC-ND-3.0-IGO CC-BY-NC-ND-4.0 CC-BY-NC-SA-1.0 CC-BY-NC-SA-2.0 CC-BY-NC-SA-2.0-DE CC-BY-NC-SA-2.0-FR CC-BY-NC-SA-2.0-UK
CC-BY-NC-SA-2.5 CC-BY-NC-SA-3.0 CC-BY-NC-SA-3.0-DE CC-BY-NC-SA-3.0-IGO CC-BY-NC-SA-4.0 CC-BY-ND-1.0 CC-BY-ND-2.0 CC-BY-ND-2.5
CC-BY-ND-3.0 CC-BY-ND-3.0-DE CC-BY-ND-4.0 CC-BY-SA-1.0 CC-BY-SA-2.0 CC-BY-SA-2.0-UK CC-BY-SA-2.1-JP CC-BY-SA-2.5
CC-BY-SA-3.0 CC-BY-SA-3.0-AT CC-BY-SA-3.0-DE CC-BY-SA-3.0-IGO CC-BY-SA-4.0 CC-PDDC CC-PDM-1.0 CC-SA-1.0
CC0-1.0 CDDL-1.0 CDDL-1.1 CDL-1.0 CDLA-Permissive-1.0 CDLA-Permissive-2.0 CDLA-Sharing-1.0 CECILL-1.0
CECILL-1.1 CECILL-2.0 CECILL-2.1 CECILL-B CECILL-C CERN-OHL-1.1 CERN-OHL-1.2 CERN-OHL-P-2.0
CERN-OHL-S-2.0 CERN-OHL-W-2.0 CFITSIO check-cvs checkmk ClArtistic Clips CMU-Mach
CMU-Mach-nodoc CNRI-Jython CNRI-Python CNRI-Python-GPL-Compatible COIL-1.0 Community-Spec-1.0 Condor-1.1 copyleft-next-0.3.0
copyleft-next-0.3.1 Cornell-Lossless-JPEG CPAL-1.0 CPL-1.0 CPOL-1.02 Cronyx Crossword CryptoSwift
CrystalStacker CUA-OPL-1.0 Cube curl cve-tou D-FSL-1.0 DEC-3-Clause diffmark
DL-DE-BY-2.0 DL-DE-ZERO-2.0 DOC DocBook-DTD DocBook-Schema DocBook-Stylesheet DocBook-XML Dotseqn
DRL-1.0 DRL-1.1 DSDP dtoa dvipdfm ECL-1.0 ECL-2.0 eCos-2.0
EFL-1.0 EFL-2.0 eGenix Elastic-2.0 Entessa EPICS EPL-1.0 EPL-2.0
ErlPL-1.1 ESA-PL-permissive-2.4 ESA-PL-strong-copyleft-2.4 ESA-PL-weak-copyleft-2.4 etalab-2.0 EUDatagrid EUPL-1.0 EUPL-1.1
EUPL-1.2 Eurosym Fair FBM FDK-AAC FDK-MPEG-H Ferguson-Twofish Frameworx-1.0
FreeBSD-DOC FreeImage FSFAP FSFAP-no-warranty-disclaimer FSFUL FSFULLR FSFULLRSD FSFULLRWD
FSL-1.1-ALv2 FSL-1.1-MIT FTL Furuseth fwlw Game-Programming-Gems GCR-docs GD
generic-xts GFDL-1.1 GFDL-1.1-invariants-only GFDL-1.1-invariants-or-later GFDL-1.1-no-invariants-only GFDL-1.1-no-invariants-or-later GFDL-1.1-only GFDL-1.1-or-later
GFDL-1.2 GFDL-1.2-invariants-only GFDL-1.2-invariants-or-later GFDL-1.2-no-invariants-only GFDL-1.2-no-invariants-or-later GFDL-1.2-only GFDL-1.2-or-later GFDL-1.3
GFDL-1.3-invariants-only GFDL-1.3-invariants-or-later GFDL-1.3-no-invariants-only GFDL-1.3-no-invariants-or-later GFDL-1.3-only GFDL-1.3-or-later Giftware GL2PS
Glide Glulxe GLWTPL gnuplot GPL-1.0 GPL-1.0+ GPL-1.0-only GPL-1.0-or-later
GPL-2.0 GPL-2.0+ GPL-2.0-only GPL-2.0-or-later GPL-2.0-with-autoconf-exception GPL-2.0-with-bison-exception GPL-2.0-with-classpath-exception GPL-2.0-with-font-exception
GPL-2.0-with-GCC-exception GPL-3.0 GPL-3.0+ GPL-3.0-only GPL-3.0-or-later GPL-3.0-with-autoconf-exception GPL-3.0-with-GCC-exception Graphics-Gems
gSOAP-1.3b gtkbook Gutmann HaskellReport HDF5 hdparm HIDAPI Hippocratic-2.1
Hippocratic-3.0-core HP-1986 HP-1989 HPND HPND-DEC HPND-doc HPND-doc-sell HPND-export-US
HPND-export-US-acknowledgement HPND-export-US-modify HPND-export2-US HPND-Fenneberg-Livingston HPND-INRIA-IMAG HPND-Intel HPND-Kevlin-Henney HPND-Markus-Kuhn
HPND-merchantability-variant HPND-MIT-disclaimer HPND-Netrek HPND-Pbmplus HPND-sell-MIT-disclaimer-xserver HPND-sell-regexpr HPND-sell-variant HPND-sell-variant-critical-systems
HPND-sell-variant-MIT-disclaimer HPND-sell-variant-MIT-disclaimer-rev HPND-SMC HPND-UC HPND-UC-export-US HTMLTIDY hyphen-bulgarian IBM-pibs
ICU IEC-Code-Components-EULA IJG IJG-short ImageMagick iMatix Imlib2 Info-ZIP
Informatica Inner-Net-2.0 InnoSetup Intel Intel-ACPI Interbase-1.0 IPA IPL-1.0
ISC ISC-Veillard ISO-permission Jam JasPer-2.0 jove JPL-image JPNIC
JSON Kastrup Kazlib Knuth-CTAN LAL-1.2 LAL-1.3 Latex2e Latex2e-translated-notice
Leptonica LGPL-2.0 LGPL-2.0+ LGPL-2.0-only LGPL-2.0-or-later LGPL-2.1 LGPL-2.1+ LGPL-2.1-only
LGPL-2.1-or-later LGPL-3.0 LGPL-3.0+ LGPL-3.0-only LGPL-3.0-or-later LGPLLR Libpng libpng-1.6.35
libpng-2.0 libselinux-1.0 libtiff libutil-David-Nugent LiLiQ-P-1.1 LiLiQ-R-1.1 LiLiQ-Rplus-1.1 Linux-man-pages-1-para
Linux-man-pages-copyleft Linux-man-pages-copyleft-2-para Linux-man-pages-copyleft-var Linux-OpenIB LOOP LPD-document LPL-1.0 LPL-1.02
LPPL-1.0 LPPL-1.1 LPPL-1.2 LPPL-1.3a LPPL-1.3c lsof Lucida-Bitmap-Fonts LZMA-SDK-9.11-to-9.20
LZMA-SDK-9.22 Mackerras-3-Clause Mackerras-3-Clause-acknowledgment magaz mailprio MakeIndex man2html Martin-Birgmeier
McPhee-slideshow metamail Minpack MIPS MirOS MIT MIT-0 MIT-advertising
MIT-Click MIT-CMU MIT-enna MIT-feh MIT-Festival MIT-Khronos-old MIT-Modern-Variant MIT-open-group
MIT-STK MIT-testregex MIT-Wu MITNFA MMIXware MMPL-1.0.1 Motosoto MPEG-SSG
mpi-permissive mpich2 MPL-1.0 MPL-1.1 MPL-2.0 MPL-2.0-no-copyleft-exception mplus MS-LPL
MS-PL MS-RL MTLL MulanPSL-1.0 MulanPSL-2.0 Multics Mup MVT-1.1
NAIST-2003 NASA-1.3 Naumen NBPL-1.0 NCBI-PD NCGL-UK-2.0 NCL NCSA
Net-SNMP NetCDF Newsletr NGPL ngrep NICTA-1.0 NIST-PD NIST-PD-fallback
NIST-PD-TNT NIST-Software NLOD-1.0 NLOD-2.0 NLPL Nokia NOSL Noweb
NPL-1.0 NPL-1.1 NPOSL-3.0 NRL NTIA-PD NTP NTP-0 Nunit
O-UDA-1.0 OAR OCCT-PL OCLC-2.0 ODbL-1.0 ODC-By-1.0 OFFIS OFL-1.0
OFL-1.0-no-RFN OFL-1.0-RFN OFL-1.1 OFL-1.1-no-RFN OFL-1.1-RFN OGC-1.0 OGDL-Taiwan-1.0 OGL-Canada-2.0
OGL-UK-1.0 OGL-UK-2.0 OGL-UK-3.0 OGTSL OLDAP-1.1 OLDAP-1.2 OLDAP-1.3 OLDAP-1.4
OLDAP-2.0 OLDAP-2.0.1 OLDAP-2.1 OLDAP-2.2 OLDAP-2.2.1 OLDAP-2.2.2 OLDAP-2.3 OLDAP-2.4
OLDAP-2.5 OLDAP-2.6 OLDAP-2.7 OLDAP-2.8 OLFL-1.3 OML OpenMDW-1.0 OpenPBS-2.3
OpenSSL OpenSSL-standalone OpenVision OPL-1.0 OPL-UK-3.0 OPUBL-1.0 OSC-1.0 OSET-PL-2.1
OSL-1.0 OSL-1.1 OSL-2.0 OSL-2.1 OSL-3.0 OSSP PADL ParaType-Free-Font-1.3
Parity-6.0.0 Parity-7.0.0 PDDL-1.0 PHP-3.0 PHP-3.01 Pixar pkgconf Plexus
pnmstitch PolyForm-Noncommercial-1.0.0 PolyForm-Small-Business-1.0.0 PostgreSQL PPL PSF-2.0 psfrag psutils
Python-2.0 Python-2.0.1 python-ldap Qhull QPL-1.0 QPL-1.0-INRIA-2004 radvd Rdisc
RHeCos-1.1 RPL-1.1 RPL-1.5 RPSL-1.0 RSA-MD RSCPL Ruby Ruby-pty
SAX-PD SAX-PD-2.0 Saxpath SCEA SchemeReport Sendmail Sendmail-8.23 Sendmail-Open-Source-1.1
SGI-B-1.0 SGI-B-1.1 SGI-B-2.0 SGI-OpenGL SGMLUG-PM SGP4 SHL-0.5 SHL-0.51
SimPL-2.0 SISSL SISSL-1.2 SL Sleepycat SMAIL-GPL SMLNJ SMPPL
SNIA snprintf SOFA softSurfer Soundex Spencer-86 Spencer-94 Spencer-99
SPL-1.0 ssh-keyscan SSH-OpenSSH SSH-short SSLeay-standalone SSPL-1.0 StandardML-NJ SugarCRM-1.1.3
SUL-1.0 Sun-PPP Sun-PPP-2000 SunPro SWL swrule Symlinks TAPR-OHL-1.0
TCL TCP-wrappers TekHVC TermReadKey TGPPL-1.0 ThirdEye threeparttable TMate
TORQUE-1.1 TOSL TPDL TPL-1.0 TrustedQSL TTWL TTYP0 TU-Berlin-1.0
TU-Berlin-2.0 Ubuntu-font-1.0 UCAR UCL-1.0 ulem UMich-Merit Unicode-3.0 Unicode-DFS-2015
Unicode-DFS-2016 Unicode-TOU UnixCrypt Unlicense Unlicense-libtelnet Unlicense-libwhirlpool UnRAR UPL-1.0
URT-RLE Vim Vixie-Cron VOSTROM VSL-1.0 W3C W3C-19980720 W3C-20150513
w3m Watcom-1.0 Widget-Workshop WordNet Wsuipa WTFNMFPL WTFPL wwl
wxWindows X11 X11-distribute-modifications-variant X11-no-permit-persons X11-swapped Xdebug-1.03 Xerox Xfig
XFree86-1.1 xinetd xkeyboard-config-Zinoviev xlock Xnet xpp XSkat xzoom
YPL-1.0 YPL-1.1 Zed Zeeff Zend-2.0 Zimbra-1.3 Zimbra-1.4 Zlib
zlib-acknowledgement ZPL-1.1 ZPL-2.0 ZPL-2.1
""".casefold().split())
# SPDX license-list 3.29.0 exception identifiers; unknown values fail closed.
SPDX_LICENSE_EXCEPTIONS = frozenset("""
389-exception Asterisk-exception Asterisk-linking-protocols-exception
Autoconf-exception-2.0 Autoconf-exception-3.0 Autoconf-exception-generic
Autoconf-exception-generic-3.0 Autoconf-exception-macro Bison-exception-1.24
Bison-exception-2.2 Bootloader-exception CGAL-linking-exception
Classpath-exception-2.0 Classpath-exception-2.0-short CLISP-exception-2.0
cryptsetup-OpenSSL-exception Digia-Qt-LGPL-exception-1.1 DigiRule-FOSS-exception
eCos-exception-2.0 erlang-otp-linking-exception Fawkes-Runtime-exception
FLTK-exception fmt-exception Font-exception-2.0 freertos-exception-2.0
GCC-exception-2.0 GCC-exception-2.0-note GCC-exception-3.1 Gmsh-exception
GNAT-exception GNOME-examples-exception GNU-compiler-exception
gnu-javamail-exception Google-Patent-WebM GPL-3.0-389-ds-base-exception
GPL-3.0-interface-exception GPL-3.0-linking-exception
GPL-3.0-linking-source-exception GPL-CC-1.0 GStreamer-exception-2005
GStreamer-exception-2008 harbour-exception i2p-gpl-java-exception
Independent-modules-exception KiCad-libraries-exception kvirc-openssl-exception
LGPL-3.0-linking-exception libpri-OpenH323-exception Libtool-exception
Linux-syscall-note LLGPL LLVM-exception LZMA-exception mif-exception
mxml-exception Nokia-Qt-exception-1.1 OCaml-LGPL-linking-exception
OCCT-exception-1.0 OpenJDK-assembly-exception-1.0 openvpn-openssl-exception
PCRE2-exception polyparse-exception PS-or-PDF-font-exception-20170817
QPL-1.0-INRIA-2004-exception Qt-GPL-exception-1.0 Qt-LGPL-exception-1.1
Qwt-exception-1.0 romic-exception RRDtool-FLOSS-exception-2.0
rsync-linking-exception SANE-exception SHL-2.0 SHL-2.1
Simple-Library-Usage-exception Spelling-Provider-LGPL-exception
sqlitestudio-OpenSSL-exception stunnel-exception SWI-exception Swift-exception
Texinfo-exception u-boot-exception-2.0 UBDL-exception
Universal-FOSS-exception-1.0 vsftpd-openssl-exception WxWindows-exception-3.1
x11vnc-openssl-exception
""".casefold().split())


def _license_requires_review(expression: str) -> bool:
    if expression in {"NONE", "NOASSERTION"}:
        return True
    tokens = re.findall(r"[A-Za-z0-9.-]+(?::[A-Za-z0-9.-]+)?\+?|[()]", expression)
    if not tokens or "".join(tokens) != re.sub(r"[ \t\r\n]+", "", expression):
        raise ValueError("E_LICENSE_UNRESOLVED")
    position = 0
    requires_review = False

    def identifier(allow_plus: bool = True, exception: bool = False) -> None:
        nonlocal position, requires_review
        if position == len(tokens) or tokens[position] in LICENSE_OPERATORS:
            raise ValueError("E_LICENSE_UNRESOLVED")
        token = tokens[position]
        position += 1
        plus = token.endswith("+")
        token = token.removesuffix("+")
        if token in {"NONE", "NOASSERTION"} or (plus and not allow_plus) or (exception and token.casefold() not in SPDX_LICENSE_EXCEPTIONS):
            raise ValueError("E_LICENSE_UNRESOLVED")
        reference = False
        if ":" in token:
            document, reference = token.split(":", 1)
            if not document.startswith("DocumentRef-") or document == "DocumentRef-" or not reference.startswith("LicenseRef-") or reference == "LicenseRef-":
                raise ValueError("E_LICENSE_UNRESOLVED")
            reference = True
        elif token.startswith("DocumentRef-") or token == "LicenseRef-":
            raise ValueError("E_LICENSE_UNRESOLVED")
        elif token.startswith("LicenseRef-"):
            reference = True
        if (reference and plus) or (not exception and not reference and token.casefold() not in SPDX_LICENSE_IDS):
            raise ValueError("E_LICENSE_UNRESOLVED")
        if plus or reference or token.casefold() not in ALLOWED_LICENSES_CASEFOLD:
            requires_review = True

    def primary() -> None:
        nonlocal position
        if position == len(tokens):
            raise ValueError("E_LICENSE_UNRESOLVED")
        if tokens[position] == "(":
            position += 1
            disjunction()
            if position == len(tokens) or tokens[position] != ")":
                raise ValueError("E_LICENSE_UNRESOLVED")
            position += 1
            return
        identifier()
        if position < len(tokens) and tokens[position] == "WITH":
            position += 1
            identifier(allow_plus=False, exception=True)

    def conjunction() -> None:
        nonlocal position
        primary()
        while position < len(tokens) and tokens[position] == "AND":
            position += 1
            primary()

    def disjunction() -> None:
        nonlocal position
        conjunction()
        while position < len(tokens) and tokens[position] == "OR":
            position += 1
            conjunction()

    disjunction()
    if position != len(tokens):
        raise ValueError("E_LICENSE_UNRESOLVED")
    return requires_review


class GateFailure(ValueError):
    """A private, test-observable failure with a safe public code."""

    def __init__(self, code: int, owner: str):
        self.code = code
        self.owner = owner
        super().__init__("E_INPUT_INVALID" if code == 65 else "E_NOT_AUTHORIZED")


def validate_supply_argv(argv: tuple[str, ...], private_root: Path | None) -> None:
    """Allow only the fixed, non-starting commands used to collect pinned supply evidence."""
    if private_root is not None and re.fullmatch(r"identity-realidp-[A-Za-z0-9_-]+", private_root.name) is None:
        raise GateFailure(69, "private_root_binding")
    syft = shutil.which("syft")
    for name, image in IMAGE_REFS.items():
        if len(argv) == 5 and argv[:4] == ("docker", "pull", "--platform", "linux/amd64") and image.fullmatch(argv[4]):
            return
        if private_root is None:
            continue
        container = f"identity-realidp-{private_root.name}-{name}"
        archive = private_root / f"{name}.tar"
        create = ("docker", "create", "--name", container, "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__")
        if (
            (len(argv) == 5 and argv[:4] == ("docker", "save", "--output", str(archive)) and image.fullmatch(argv[4]))
            or (len(argv) == len(create) + 1 and argv[:-1] == create and image.fullmatch(argv[-1]))
            or argv == ("docker", "cp", f"{container}:/", str(private_root / f"{name}-root"))
            or argv == ("docker", "rm", container)
            or argv == ("docker", "ps", "-aq", "--filter", f"name={container}")
            or (syft is not None and argv == (syft, "scan", f"docker-archive:{archive}", "-o", f"spdx-json={private_root / (name + '.spdx.json')}"))
        ):
            return
    raise GateFailure(69, "supply_argv_exact")


def read_env_pins(env: dict[str, str]) -> dict[str, Any]:
    """Parse the workflow-env pins once; callers receive only typed, already-checked values."""
    images: dict[str, dict[str, str]] = {}
    for name, (variable, host, repository) in IMAGE_SOURCES.items():
        match = re.fullmatch(re.escape(f"{host}/{repository}:") + r"([A-Za-z0-9_][A-Za-z0-9_.-]{0,127})@(sha256:[0-9a-f]{64})", env.get(variable, ""))
        if match is None:
            raise GateFailure(65, variable)
        images[name] = {"version": match[1], "host": host, "repository": repository, "image": f"{host}/{repository}", "index_digest": match[2]}
    version = env.get(NPM_VERSION_ENV, "")
    if re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version) is None:
        raise GateFailure(65, NPM_VERSION_ENV)
    npm = {
        name: {
            "version": version,
            "metadata": f"https://registry.npmjs.org/{name}/{version}",
            "tarball": f"https://registry.npmjs.org/{name}/-/{name}-{version}.tgz",
            "license": "Apache-2.0",
        }
        for name in NPM_PACKAGES
    }
    return {"images": images, "npm": npm}


def validate_supply_manifest(raw: bytes, root: Path, pins: dict[str, Any]) -> dict[str, Any]:
    """Check exact supply tuples, legal gate, and closed in-root evidence refs."""
    record = strict_json_loads(raw, max_bytes=16_777_216)
    required = {"schema_version", "checkout_oid", "images", "npm", "components", "files", "audit"}
    if not isinstance(record, dict) or set(record) != required or type(record.get("schema_version")) is not int or record["schema_version"] != 1:
        raise EvidenceError("E_SCHEMA")
    if not isinstance(record.get("checkout_oid"), str) or not re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", record["checkout_oid"]):
        raise ValueError("E_SUPPLY_DRIFT")
    images, packages, components, files, audit = (record.get(k) for k in ("images", "npm", "components", "files", "audit"))
    if not isinstance(images, list) or len(images) != len(pins["images"]) or not isinstance(packages, list) or len(packages) != len(pins["npm"]) or not isinstance(components, list) or not components or not isinstance(files, list) or not files:
        raise EvidenceError("E_SCHEMA")
    if not isinstance(audit, dict) or set(audit) != {"status", "unresolved_count", "scan_scope", "scanner_version"}:
        raise EvidenceError("E_SCHEMA")
    if audit.get("status") not in {"pass", "blocked"} or type(audit.get("unresolved_count")) is not int or audit["unresolved_count"] < 0 or audit.get("scan_scope") != "squashed" or audit.get("scanner_version") != "v1.57.2":
        raise EvidenceError("E_SCHEMA")
    if {x.get("name") for x in images if isinstance(x, dict)} != set(pins["images"]):
        raise ValueError("E_SUPPLY_DRIFT")
    for image in images:
        if not isinstance(image, dict) or set(image) != {"name", "version", "platform", "index_digest", "child_digest", "config_digest", "manifest_sha256", "layers"}:
            raise EvidenceError("E_SCHEMA")
        pin = pins["images"][image["name"]]
        if (image["version"], image["platform"], image["index_digest"]) != (pin["version"], "linux/amd64", pin["index_digest"]):
            raise ValueError("E_SUPPLY_DRIFT")
        if not isinstance(image["layers"], list) or not image["layers"] or not re.fullmatch(r"[0-9a-f]{64}", str(image["manifest_sha256"])):
            raise EvidenceError("E_SCHEMA")
        for layer in image["layers"]:
            if not isinstance(layer, dict) or set(layer) != {"digest", "size"} or not re.fullmatch(r"sha256:[0-9a-f]{64}", str(layer["digest"])) or type(layer["size"]) is not int or layer["size"] < 1:
                raise EvidenceError("E_SCHEMA")
    if {x.get("name") for x in packages if isinstance(x, dict)} != set(pins["npm"]):
        raise ValueError("E_SUPPLY_DRIFT")
    needed: dict[str, str] = {}
    for package in packages:
        if not isinstance(package, dict) or set(package) != {"name", "version", "url", "sha256", "integrity", "legal_members"}:
            raise EvidenceError("E_SCHEMA")
        pin = pins["npm"][package["name"]]
        if (package["version"], package["url"]) != (pin["version"], pin["tarball"]) or not isinstance(package["integrity"], str) or re.fullmatch(r"sha512-[A-Za-z0-9+/]{86}==", package["integrity"]) is None:
            raise ValueError("E_SUPPLY_DRIFT")
        if not isinstance(package["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", package["sha256"]):
            raise EvidenceError("E_SCHEMA")
        if not isinstance(package["legal_members"], list) or not package["legal_members"]:
            raise ValueError("E_LICENSE_UNRESOLVED")
        for ref in package["legal_members"]:
            _add_reference(needed, ref)
    allowed_supplies = {"pocket-id", "playwright-image", "playwright-npm", "playwright-core-npm"}
    component_keys = {"supply", "name", "version", "purl", "license_expression", "license_files", "notice_files", "scope", "decision", "decision_reference"}
    for component in components:
        if not isinstance(component, dict) or set(component) != component_keys or component["supply"] not in allowed_supplies or component["scope"] != "synthetic_hosted_CI_only_not_product" or component["decision"] not in {"policy_allowed", "existing_exception", "unreviewed", "blocked"}:
            raise EvidenceError("E_SCHEMA")
        expression = component["license_expression"]
        if not isinstance(expression, str) or not expression or component["decision"] == "blocked":
            raise ValueError("E_LICENSE_UNRESOLVED")
        if _license_requires_review(expression) != (component["decision"] == "unreviewed"):
            raise ValueError("E_LICENSE_UNRESOLVED")
        if not isinstance(component["license_files"], list) or (
            component["supply"] in {"playwright-npm", "playwright-core-npm"} and not component["license_files"]
        ) or not isinstance(component["notice_files"], list):
            raise ValueError("E_LICENSE_UNRESOLVED")
        for ref in component["license_files"] + component["notice_files"]:
            _add_reference(needed, ref)
    roles = {"license", "notice", "sbom", "public_manifest", "lock", "audit_report"}
    available: dict[str, str] = {}
    available_roles: dict[str, str] = {}
    for item in files:
        if not isinstance(item, dict) or set(item) != {"path", "sha256", "role"} or item["role"] not in roles:
            raise EvidenceError("E_SCHEMA")
        name = item["path"]
        if not isinstance(name, str) or not re.fullmatch(r"(?:legal|notice|metadata|sbom)/[A-Za-z0-9._/-]+", name) or any(x in {".", ".."} for x in PurePosixPath(name).parts):
            raise ValueError("E_EVIDENCE_PATH")
        if name in available or not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
            raise EvidenceError("E_SCHEMA")
        expected_prefix = {"license": "legal/", "notice": "notice/", "sbom": "sbom/", "public_manifest": "metadata/", "lock": "metadata/", "audit_report": "metadata/"}[item["role"]]
        if not name.startswith(expected_prefix):
            raise EvidenceError("E_SCHEMA")
        available[name] = item["sha256"]
        available_roles[name] = item["role"]
    if any(name not in available or available[name] != digest for name, digest in needed.items()):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if any(role in {"license", "notice"} and name not in needed for name, role in available_roles.items()):
        raise ValueError("E_EVIDENCE_REFERENCE")
    root_real = root.resolve(strict=True)
    for name, digest in available.items():
        path = root / name
        current = root
        for part in PurePosixPath(name).parts:
            current = current / part
            if current.is_symlink():
                raise ValueError("E_EVIDENCE_PATH")
        resolved = path.resolve(strict=True)
        if root_real not in resolved.parents or not resolved.is_file() or hashlib.sha256(resolved.read_bytes()).hexdigest() != digest:
            raise ValueError("E_EVIDENCE_HASH")
    _validate_supply_inventory(record, root, available_roles, pins)
    if audit["status"] != "pass" or audit["unresolved_count"] != 0:
        raise ValueError("E_LICENSE_UNRESOLVED")
    return record


def _validate_supply_inventory(record: dict[str, Any], root: Path, roles: dict[str, str], pins: dict[str, Any]) -> None:
    expected_fixed = {"metadata/package-lock.json", "metadata/audit-report.json"}
    for image in record["images"]:
        name = image["name"]
        expected_fixed.update({f"metadata/{name}-{part}.json" for part in ("index", "child", "config")})
        expected_fixed.add(f"sbom/{name}.spdx.json")
    if any(roles.get(path) != "public_manifest" for path in expected_fixed if path.startswith("metadata/") and path not in {"metadata/package-lock.json", "metadata/audit-report.json"}):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if roles.get("metadata/package-lock.json") != "lock" or roles.get("metadata/audit-report.json") != "audit_report":
        raise ValueError("E_EVIDENCE_REFERENCE")
    if any(roles.get(f"sbom/{image['name']}.spdx.json") != "sbom" for image in record["images"]):
        raise ValueError("E_EVIDENCE_REFERENCE")
    if not expected_fixed.issubset(roles):
        raise ValueError("E_EVIDENCE_REFERENCE")
    referenced_legal = {path for path, role in roles.items() if role in {"license", "notice"}}
    if set(roles) != expected_fixed | referenced_legal:
        raise ValueError("E_EVIDENCE_REFERENCE")

    for image in record["images"]:
        name = image["name"]
        child_raw = (root / f"metadata/{name}-child.json").read_bytes()
        child_digest, config_digest, layers = validate_image_metadata(
            (root / f"metadata/{name}-index.json").read_bytes(), child_raw,
            (root / f"metadata/{name}-config.json").read_bytes(), pins["images"][name]["index_digest"],
        )
        if (image["child_digest"], image["config_digest"]) != (child_digest, config_digest):
            raise ValueError("E_SUPPLY_DRIFT")
        if image["manifest_sha256"] != hashlib.sha256(child_raw).hexdigest() or image["layers"] != layers:
            raise ValueError("E_SUPPLY_MISMATCH_LAYERS")

    validate_lock_closure(
        (root / "metadata/package-lock.json").read_bytes(),
        {package["name"]: package for package in record["npm"]},
    )
    audit_report = strict_json_loads((root / "metadata/audit-report.json").read_bytes())
    if not isinstance(audit_report, dict) or set(audit_report) != {"scanner_version", "unresolved_count", "notice_absent", "license_absent", "license_unreviewed", "scan_scope"}:
        raise EvidenceError("E_SCHEMA")
    if audit_report["scanner_version"] != "v1.57.2" or type(audit_report["unresolved_count"]) is not int or not isinstance(audit_report["license_absent"], list) or not isinstance(audit_report["license_unreviewed"], list) or audit_report["scan_scope"] != "squashed":
        raise EvidenceError("E_SCHEMA")

    expected_components: list[tuple[str, str, str, str | None, str]] = []
    for image in record["images"]:
        name = image["name"]
        supply = "pocket-id" if name == "pocket-id" else "playwright-image"
        sbom = strict_json_loads((root / f"sbom/{name}.spdx.json").read_bytes())
        packages = sbom.get("packages") if isinstance(sbom, dict) else None
        if not isinstance(packages, list) or not packages:
            raise ValueError("E_INVENTORY_MISMATCH")
        package_ids: set[str] = set()
        for package in packages:
            if not isinstance(package, dict) or not isinstance(package.get("SPDXID"), str) or not isinstance(package.get("name"), str) or not package["name"] or not isinstance(package.get("versionInfo"), str) or not package["versionInfo"]:
                raise EvidenceError("E_SCHEMA")
            if package["SPDXID"] in package_ids:
                raise EvidenceError("E_SCHEMA")
            package_ids.add(package["SPDXID"])
            references = package.get("externalRefs", [])
            if not isinstance(references, list):
                raise EvidenceError("E_SCHEMA")
            purls = [ref.get("referenceLocator") for ref in references if isinstance(ref, dict) and ref.get("referenceType") == "purl"]
            if len(purls) != 1 or not isinstance(purls[0], str) or not purls[0]:
                raise ValueError("E_INVENTORY_MISMATCH")
            license_expression = package.get("licenseConcluded")
            if not isinstance(license_expression, str) or not license_expression:
                raise ValueError("E_LICENSE_UNRESOLVED")
            expected_components.append((supply, package["name"], package["versionInfo"], purls[0], license_expression))

    for package in record["npm"]:
        name = package["name"]
        expected_components.append(("playwright-npm" if name == "playwright" else "playwright-core-npm", name, package["version"], f"pkg:npm/{name}@{package['version']}", "Apache-2.0"))
    actual_components = [
        (item["supply"], item["name"], item["version"], item["purl"], item["license_expression"])
        for item in record["components"]
    ]
    if len(actual_components) != len(set(actual_components)) or sorted(actual_components) != sorted(expected_components):
        raise ValueError("E_INVENTORY_MISMATCH")

    license_absent = [
        {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
        for item in record["components"] if not item["license_files"]
    ]
    notice_absent = [
        {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
        for item in record["components"] if not item["notice_files"]
    ]
    license_unreviewed = [
        {"name": item["name"], "version": item["version"], "purl": item["purl"], "license_expression": item["license_expression"]}
        for item in record["components"] if item["decision"] == "unreviewed"
    ]
    if audit_report["unresolved_count"] != 0 or audit_report["license_absent"] != license_absent or audit_report["notice_absent"] != notice_absent or audit_report["license_unreviewed"] != license_unreviewed:
        raise ValueError("E_LICENSE_UNRESOLVED")


def _add_reference(references: dict[str, str], item: object) -> None:
    if not isinstance(item, dict) or set(item) != {"path", "sha256"} or not isinstance(item["sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", item["sha256"]):
        raise EvidenceError("E_SCHEMA")
    name = item["path"]
    if not isinstance(name, str) or not re.fullmatch(r"(?:legal|notice|metadata|sbom)/[A-Za-z0-9._/-]+", name) or any(x in {".", ".."} for x in PurePosixPath(name).parts):
        raise ValueError("E_EVIDENCE_PATH")
    if name in references and references[name] != item["sha256"]:
        raise EvidenceError("E_SCHEMA")
    references[name] = item["sha256"]


def verify_blob(raw_bytes: bytes, expected_digest: str, algorithm: str) -> str:
    if not isinstance(raw_bytes, bytes) or not isinstance(expected_digest, str):
        raise EvidenceError("E_SCHEMA")
    if algorithm == "sha256":
        expected = expected_digest.removeprefix("sha256:")
        if not re.fullmatch(r"[0-9a-f]{64}", expected):
            raise EvidenceError("E_SCHEMA")
        if hashlib.sha256(raw_bytes).hexdigest() != expected:
            raise ValueError("E_SUPPLY_MISMATCH_SHA256")
        return expected_digest
    if algorithm == "sha512":
        if not expected_digest.startswith("sha512-"):
            raise EvidenceError("E_SCHEMA")
        try:
            expected = base64.b64decode(expected_digest[7:], validate=True)
        except ValueError as error:
            raise ValueError("E_SUPPLY_MISMATCH_SHA512") from error
        if hashlib.sha512(raw_bytes).digest() != expected:
            raise ValueError("E_SUPPLY_MISMATCH_SHA512")
        return expected_digest
    raise EvidenceError("E_SCHEMA")


def validate_lock_closure(raw_lock: bytes, npm_pins: dict[str, dict[str, str]]) -> None:
    lock = strict_json_loads(raw_lock, max_bytes=4_194_304)
    packages = lock.get("packages") if isinstance(lock, dict) else None
    expected = {"": None, **{f"node_modules/{name}": pin for name, pin in npm_pins.items()}}
    if (
        not isinstance(lock, dict)
        or lock.get("lockfileVersion") != 3
        or lock.get("requires") is not True
        or not isinstance(packages, dict)
        or set(packages) != set(expected)
        or not isinstance(packages[""], dict)
    ):
        raise ValueError("E_LOCK_CLOSURE")
    for name, pin in expected.items():
        if pin is None:
            continue
        package_name = name.rsplit("/", 1)[1]
        package = packages[name]
        required = {"version", "resolved", "integrity"}
        if package_name == "playwright":
            required.add("dependencies")
        if (
            not isinstance(package, dict)
            or set(package) != required
            or package.get("version") != pin["version"]
            or package.get("resolved") != pin["url"]
            or package.get("integrity") != pin["integrity"]
            or (package_name == "playwright" and package["dependencies"] != {"playwright-core": npm_pins["playwright-core"]["version"]})
        ):
            raise ValueError("E_LOCK_CLOSURE")


def validate_npm_metadata(raw: bytes, name: str, pin: dict[str, str]) -> str:
    metadata = strict_json_loads(raw, max_bytes=4_194_304)
    dist = metadata.get("dist") if isinstance(metadata, dict) else None
    integrity = dist.get("integrity") if isinstance(dist, dict) else None
    if (
        not isinstance(metadata, dict)
        or metadata.get("name") != name
        or metadata.get("version") != pin["version"]
        or not isinstance(dist, dict)
        or dist.get("tarball") != pin["tarball"]
        or not isinstance(integrity, str)
        or re.fullmatch(r"sha512-[A-Za-z0-9+/]{86}==", integrity) is None
    ):
        raise ValueError("E_NPM_METADATA_MISMATCH")
    return integrity


def _child_digest(index: object) -> str:
    """The single linux/amd64 child an index names; the caller has already checked the index bytes."""
    descriptors = index.get("manifests") if isinstance(index, dict) else None
    if not isinstance(descriptors, list):
        raise EvidenceError("E_SCHEMA")
    matches = [
        descriptor.get("digest") for descriptor in descriptors
        if isinstance(descriptor, dict) and descriptor.get("platform") == {"os": "linux", "architecture": "amd64"}
    ]
    if len(matches) != 1 or not isinstance(matches[0], str) or DIGEST.fullmatch(matches[0]) is None:
        raise ValueError("E_SUPPLY_MISMATCH_INDEX_CHILD")
    return matches[0]


def _config_digest(child: object) -> str:
    config = child.get("config") if isinstance(child, dict) else None
    digest = config.get("digest") if isinstance(config, dict) else None
    if not isinstance(digest, str) or DIGEST.fullmatch(digest) is None:
        raise ValueError("E_SUPPLY_MISMATCH_CONFIG")
    return digest


def validate_registry(index: object, child: object, config: object) -> list[dict[str, Any]]:
    _child_digest(index)
    _config_digest(child)
    if not isinstance(config, dict) or config.get("os") != "linux" or config.get("architecture") != "amd64":
        raise ValueError("E_SUPPLY_MISMATCH_CONFIG_PLATFORM")
    layers = child.get("layers") if isinstance(child, dict) else None
    if not isinstance(layers, list) or not layers:
        raise EvidenceError("E_SCHEMA")
    for layer in layers:
        if (
            not isinstance(layer, dict)
            or not isinstance(layer.get("digest"), str)
            or not re.fullmatch(r"sha256:[0-9a-f]{64}", layer["digest"])
            or type(layer.get("size")) is not int
            or layer["size"] < 1
        ):
            raise EvidenceError("E_SCHEMA")
    return [{"digest": layer["digest"], "size": layer["size"]} for layer in layers]


def _image_has_no_declared_volumes(config: Any) -> bool:
    image_config = config.get("config") if isinstance(config, dict) else None
    return isinstance(image_config, dict) and image_config.get("Volumes") in (None, {})


def validate_image_metadata(index_raw: bytes, child_raw: bytes, config_raw: bytes, index_digest: str) -> tuple[str, str, list[dict[str, Any]]]:
    """Bind the index to its pin, then the child and config to the digests the index and child name."""
    verify_blob(index_raw, index_digest, "sha256")
    index = strict_json_loads(index_raw)
    child_digest = _child_digest(index)
    verify_blob(child_raw, child_digest, "sha256")
    child = strict_json_loads(child_raw)
    config_digest = _config_digest(child)
    verify_blob(config_raw, config_digest, "sha256")
    return child_digest, config_digest, validate_registry(index, child, strict_json_loads(config_raw))


def reject_secret_material(buffers: list[bytes], canaries: list[bytes]) -> None:
    for canary in canaries:
        if not canary:
            raise EvidenceError("E_SCHEMA")
        encoded = {canary, base64.b64encode(canary), canary.hex().encode("ascii"), quote_from_bytes(canary, safe="").encode("ascii")}
        if any(secret in data for secret in encoded for data in buffers):
            raise ValueError("E_CANARY_DETECTED")


def strict_release_json(raw: bytes, max_bytes: int) -> dict[str, Any]:
    """Parse one bounded UTF-8 JSON value without normalizing its bytes."""
    if not isinstance(raw, bytes) or len(raw) > max_bytes:
        raise EvidenceError("E_LIMIT")
    if not raw.endswith(b"\n") or raw.endswith(b"\n\n") or b"\r" in raw or b"\x00" in raw or raw.startswith(b"\xef\xbb\xbf"):
        raise EvidenceError("E_JSON_ENCODING")
    try:
        text = raw.decode("utf-8", errors="strict")
    except UnicodeDecodeError as error:
        raise EvidenceError("E_JSON_UTF8") from error
    depth = 0
    in_string = False
    escaped = False
    for character in text:
        if in_string:
            if escaped:
                escaped = False
            elif character == "\\":
                escaped = True
            elif character == '"':
                in_string = False
        elif character == '"':
            in_string = True
        elif character in "[{":
            depth += 1
            if depth > 32:
                raise EvidenceError("E_LIMIT")
        elif character in "]}":
            depth -= 1
            if depth < 0:
                raise EvidenceError("E_JSON_INVALID")
    if depth != 0 or in_string:
        raise EvidenceError("E_JSON_INVALID")

    def pairs(items: list[tuple[str, object]]) -> dict[str, object]:
        result: dict[str, object] = {}
        for key, value in items:
            if key in result:
                raise EvidenceError("E_JSON_DUPLICATE")
            result[key] = value
        return result

    try:
        value = json.loads(text, object_pairs_hook=pairs, parse_constant=lambda _: (_ for _ in ()).throw(EvidenceError("E_JSON_NONFINITE")))
    except (json.JSONDecodeError, RecursionError) as error:
        raise EvidenceError("E_JSON_INVALID") from error
    if not isinstance(value, dict):
        raise EvidenceError("E_SCHEMA")
    pending: list[object] = [value]
    count = 0
    while pending:
        item = pending.pop()
        count += 1
        if count > 1_048_576:
            raise EvidenceError("E_LIMIT")
        if isinstance(item, dict):
            for key, child in item.items():
                try:
                    key.encode("utf-8", errors="strict")
                except UnicodeEncodeError as error:
                    raise EvidenceError("E_JSON_UTF8") from error
                pending.append(child)
        elif isinstance(item, list):
            pending.extend(item)
        elif isinstance(item, str):
            try:
                item.encode("utf-8", errors="strict")
            except UnicodeEncodeError as error:
                raise EvidenceError("E_JSON_UTF8") from error
    return value


def _safe_relative_path(value: object, owner: str) -> str:
    if not isinstance(value, str) or not value or len(value.encode("utf-8", errors="strict")) > 1024 or "\\" in value or value.startswith("/") or re.match(r"^[A-Za-z]:", value):
        raise GateFailure(65, owner)
    parts = value.split("/")
    if any(part in {"", ".", ".."} for part in parts):
        raise GateFailure(65, owner)
    return value


def validate_supply(manifest: bytes, public_files: dict[str, bytes], pins: dict[str, Any]) -> dict[str, Any]:
    """Validate the supply manifest and every referenced public member."""
    if not isinstance(manifest, bytes) or not isinstance(public_files, dict):
        raise EvidenceError("E_SCHEMA")
    parsed_manifest = strict_json_loads(manifest, max_bytes=16_777_216)
    if not isinstance(parsed_manifest, dict):
        raise EvidenceError("E_SCHEMA")
    rows = parsed_manifest.get("files")
    if not isinstance(rows, list) or any(not isinstance(item, dict) or not isinstance(item.get("path"), str) for item in rows):
        raise EvidenceError("E_SCHEMA")
    paths = [item["path"] for item in rows]
    if len(paths) != len(set(paths)) or set(paths) != set(public_files):
        raise GateFailure(65, "supply_file_closure")
    with tempfile.TemporaryDirectory(prefix="identity-realidp-", dir=os.environ.get("TMPDIR")) as directory:
        root = Path(directory)
        for name, data in public_files.items():
            safe = _safe_relative_path(name, "supply_file_path")
            if not isinstance(data, bytes):
                raise EvidenceError("E_SCHEMA")
            target = root / safe
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            target.chmod(0o600)
        manifest_path = root / "metadata/supply.json"
        manifest_path.parent.mkdir(parents=True, exist_ok=True)
        manifest_path.write_bytes(manifest)
        manifest_path.chmod(0o600)
        return validate_supply_manifest(manifest, root, pins)


def verify_supply_root(root: Path, pins: dict[str, Any]) -> dict[str, Any]:
    if not isinstance(root, Path) or root.is_symlink() or not root.is_dir():
        raise GateFailure(65, "verify_root")
    manifest_path = root / "metadata/supply.json"
    if manifest_path.is_symlink() or not manifest_path.is_file():
        raise GateFailure(65, "verify_manifest")
    manifest = manifest_path.read_bytes()
    record = strict_release_json(manifest, 16_777_216)
    rows = record.get("files")
    if not isinstance(rows, list) or any(not isinstance(item, dict) or not isinstance(item.get("path"), str) for item in rows):
        raise GateFailure(65, "verify_file_record")
    listed_paths = [item["path"] for item in rows]
    if len(listed_paths) != len(set(listed_paths)):
        raise GateFailure(65, "verify_file_record")
    expected_paths = {"metadata/supply.json", "SHA256SUMS", *listed_paths}
    observed_paths: set[str] = set()
    for current, directories, names in os.walk(root, followlinks=False):
        current_path = Path(current)
        for name in directories:
            if (current_path / name).is_symlink():
                raise GateFailure(65, "verify_file_symlink")
        for name in names:
            path = current_path / name
            if path.is_symlink() or not path.is_file():
                raise GateFailure(65, "verify_file_type")
            observed_paths.add(path.relative_to(root).as_posix())
    if observed_paths != expected_paths:
        raise GateFailure(65, "verify_root_closure")
    files: dict[str, bytes] = {}
    checksum_inputs = {"metadata/supply.json": manifest}
    for item in rows:
        relative = _safe_relative_path(item["path"], "verify_file_path")
        current = root
        for part in PurePosixPath(relative).parts:
            current = current / part
            if current.is_symlink():
                raise GateFailure(65, "verify_file_symlink")
        resolved = (root / relative).resolve(strict=True)
        if root.resolve(strict=True) not in resolved.parents or not resolved.is_file():
            raise GateFailure(65, "verify_file_path")
        files[relative] = resolved.read_bytes()
        checksum_inputs[relative] = files[relative]
    checksum_text = "".join(
        f"{hashlib.sha256(data).hexdigest()}  {name}\n"
        for name, data in sorted(checksum_inputs.items())
    ).encode("ascii")
    if (root / "SHA256SUMS").read_bytes() != checksum_text:
        raise GateFailure(69, "verify_checksums")
    return validate_supply(manifest, files, pins)


def release_artifact(public_tree: dict[str, Path], controlled_buffers: dict[str, bytes], private_canaries: list[bytes], cleanup_readback: Any) -> list[str]:
    """Return a fixed allowlist only after secret scan and cleanup readback."""
    if set(public_tree) != {"supply-evidence.tar"}:
        raise GateFailure(65, "artifact_allowlist")
    source = public_tree["supply-evidence.tar"]
    if source.is_symlink() or not source.is_file():
        raise GateFailure(65, "artifact_member_type")
    raw = source.read_bytes()
    reject_secret_material([raw, *controlled_buffers.values()], private_canaries)
    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:") as archive:
        names = archive.getnames()
        if not names or len(names) != len(set(names)) or any(_safe_relative_path(name, "artifact_tar_path") != name for name in names):
            raise GateFailure(65, "artifact_tar_members")
        if any(not member.isfile() for member in archive.getmembers()):
            raise GateFailure(65, "artifact_tar_type")
        for member in archive.getmembers():
            stream = archive.extractfile(member)
            if stream is None:
                raise GateFailure(65, "artifact_tar_read")
            reject_secret_material([stream.read()], private_canaries)
    if not callable(cleanup_readback):
        raise GateFailure(69, "cleanup_readback_missing")
    cleanup = cleanup_readback()
    if not isinstance(cleanup, dict) or cleanup.get("containers") != [] or cleanup.get("volumes") != [] or cleanup.get("private_root_exists") is not False:
        raise GateFailure(69, "cleanup_incomplete")
    return [".ci-evidence/identity-realidp-supply/supply-evidence.tar"]


def _syft_component_evidence(image_name: str, supply_name: str, sbom_raw: bytes, rootfs: Path) -> tuple[list[dict[str, Any]], dict[str, bytes]]:
    sbom = strict_json_loads(sbom_raw, max_bytes=16_777_216)
    packages = sbom.get("packages") if isinstance(sbom, dict) else None
    if not isinstance(packages, list) or not packages:
        raise GateFailure(65, "syft_inventory")
    legal_files: list[tuple[str, str, bytes]] = []
    for current, directories, names in os.walk(rootfs, followlinks=False):
        current_path = Path(current)
        directories[:] = sorted(name for name in directories if not (current_path / name).is_symlink())
        for name in sorted(names):
            path = current_path / name
            basename = name.casefold()
            if not basename.startswith(("license", "licence", "copying", "copyright", "notice", "third-party-notices")):
                continue
            if path.is_symlink() or not path.is_file():
                continue
            role = "notice" if basename.startswith(("notice", "third-party-notices")) else "license"
            relative = path.relative_to(rootfs).as_posix()
            legal_files.append((relative, role, path.read_bytes()))
    components: list[dict[str, Any]] = []
    public_files: dict[str, bytes] = {}
    package_ids: set[str] = set()
    for package in packages:
        if not isinstance(package, dict) or not isinstance(package.get("SPDXID"), str) or not isinstance(package.get("name"), str) or not package["name"] or not isinstance(package.get("versionInfo"), str) or not package["versionInfo"]:
            raise GateFailure(65, "syft_package_shape")
        if package["SPDXID"] in package_ids:
            raise GateFailure(65, "syft_package_duplicate")
        package_ids.add(package["SPDXID"])
        references = package.get("externalRefs", [])
        if not isinstance(references, list):
            raise GateFailure(65, "syft_purl_shape")
        purls = [item.get("referenceLocator") for item in references if isinstance(item, dict) and item.get("referenceType") == "purl"]
        expression = package.get("licenseConcluded")
        if len(purls) != 1 or not isinstance(purls[0], str) or not isinstance(expression, str) or not expression:
            raise GateFailure(65, "syft_package_identity")
        package_name = package["name"].casefold()
        package_matches = [item for item in legal_files if package_name in {part.casefold() for part in PurePosixPath(item[0]).parts[:-1]}]
        license_files: list[dict[str, str]] = []
        notice_files: list[dict[str, str]] = []
        for relative, role, data in package_matches:
            directory = "notice" if role == "notice" else "legal"
            path = f"{directory}/image/{image_name}/{relative}"
            public_files[path] = data
            ref = {"path": path, "sha256": hashlib.sha256(data).hexdigest()}
            (notice_files if role == "notice" else license_files).append(ref)
        decision = "unreviewed" if _license_requires_review(expression) else "policy_allowed"
        components.append({
            "supply": supply_name, "name": package["name"], "version": package["versionInfo"], "purl": purls[0],
            "license_expression": expression, "license_files": license_files, "notice_files": notice_files,
            "scope": "synthetic_hosted_CI_only_not_product", "decision": decision,
            "decision_reference": "docs/licensing/dependency-policy.md",
        })
    return components, public_files


def _npm_package_evidence(name: str, archive_raw: bytes, pinned: dict[str, Any]) -> tuple[dict[str, Any], list[tuple[str, str, bytes]]]:
    package_json: dict[str, Any] | None = None
    members: list[tuple[str, str, bytes]] = []
    seen: set[str] = set()
    try:
        with tarfile.open(fileobj=io.BytesIO(archive_raw), mode="r:gz") as archive:
            for member in archive.getmembers():
                if not member.name.startswith("package/"):
                    continue
                safe_name = _safe_relative_path(member.name, "npm_archive_path")
                if safe_name in seen:
                    raise GateFailure(65, "npm_archive_duplicate")
                seen.add(safe_name)
                if safe_name == "package/package.json":
                    if not member.isfile():
                        raise GateFailure(65, "npm_package_metadata")
                    stream = archive.extractfile(member)
                    if stream is None:
                        raise GateFailure(65, "npm_package_metadata")
                    parsed = strict_json_loads(stream.read(), max_bytes=65536)
                    if not isinstance(parsed, dict):
                        raise GateFailure(65, "npm_package_metadata")
                    package_json = parsed
                    continue
                if not member.isfile():
                    continue
                basename = PurePosixPath(safe_name).name.casefold()
                if basename.startswith(("license", "licence", "copying", "copyright")):
                    role = "license"
                    destination = "legal/npm"
                elif basename.startswith(("notice", "third-party-notices")):
                    role = "notice"
                    destination = "notice/npm"
                else:
                    continue
                stream = archive.extractfile(member)
                if stream is None:
                    raise GateFailure(65, "npm_legal_member")
                relative = "/".join((destination, name, safe_name.removeprefix("package/")))
                members.append((relative, role, stream.read()))
    except (tarfile.TarError, EOFError, OSError):
        raise GateFailure(65, "npm_archive") from None
    if package_json is None or package_json.get("name") != name or package_json.get("version") != pinned.get("version") or package_json.get("license") != pinned.get("license"):
        raise GateFailure(65, "npm_package_pin")
    if not any(role == "license" for _, role, _ in members):
        raise GateFailure(65, "npm_license_missing")
    return package_json, members


def _run(argv: tuple[str, ...], private_root: Path | None, controlled_buffers: dict[str, bytes]) -> bytes:
    validate_supply_argv(argv, private_root)
    completed = subprocess.run(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    controlled_buffers[f"process-{len(controlled_buffers)}"] = completed.stdout + completed.stderr
    if completed.returncode != 0:
        raise GateFailure(69, "supply_process")
    return completed.stdout


def run_supply(pins: dict[str, Any], checkout_oid: str, root: Path) -> int:
    controlled_buffers: dict[str, bytes] = {}
    public_files: dict[str, bytes] = {}
    file_roles: dict[str, str] = {}
    images: list[dict[str, Any]] = []
    image_refs: dict[str, str] = {}
    npm_packages: list[dict[str, Any]] = []
    components: list[dict[str, Any]] = []

    def add_public(path: str, data: bytes, role: str) -> None:
        if path in public_files:
            raise GateFailure(65, "supply_duplicate_path")
        public_files[path] = data
        file_roles[path] = role

    def fetch(name: str, url: str, expected: str, algorithm: str, headers: dict[str, str] | None = None, bearer_token: str | None = None) -> bytes:
        request = Request(url, headers=headers or {})
        if bearer_token is not None:
            request.add_unredirected_header("Authorization", f"Bearer {bearer_token}")
        with urlopen(request, timeout=60) as response:
            raw = response.read()
        verify_blob(raw, expected, algorithm)
        controlled_buffers[name] = raw
        return raw

    accept = ", ".join((
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    ))
    registry_tokens: list[bytes] = []
    for name, pin in pins["images"].items():
        auth_headers: dict[str, str] = {"Accept": accept}
        bearer_token = None
        if pin["host"] == "ghcr.io":
            token_query = urlencode({"service": pin["host"], "scope": f"repository:{pin['repository']}:pull"})
            with urlopen(Request(f"https://{pin['host']}/token?{token_query}", headers={"Accept": "application/json"}), timeout=60) as response:
                token_response = response.read()
            token_record = strict_json_loads(token_response)
            token = token_record.get("token") if isinstance(token_record, dict) else None
            if not isinstance(token, str) or not token:
                raise GateFailure(69, "registry_auth_token")
            registry_tokens.append(token.encode("ascii"))
            bearer_token = token
        base = f"https://{pin['host']}/v2/{pin['repository']}"
        index_raw = fetch(f"{name}-index", f"{base}/manifests/{pin['index_digest']}", pin["index_digest"], "sha256", auth_headers, bearer_token)
        child_digest = _child_digest(strict_json_loads(index_raw))
        child_raw = fetch(f"{name}-child", f"{base}/manifests/{child_digest}", child_digest, "sha256", auth_headers, bearer_token)
        config_digest = _config_digest(strict_json_loads(child_raw))
        config_raw = fetch(f"{name}-config", f"{base}/blobs/{config_digest}", config_digest, "sha256", auth_headers, bearer_token)
        child_digest, config_digest, layers = validate_image_metadata(index_raw, child_raw, config_raw, pin["index_digest"])
        if not _image_has_no_declared_volumes(strict_json_loads(config_raw)):
            raise GateFailure(69, "image_volume_binding")
        image_refs[name] = f"{pin['image']}@{child_digest}"
        images.append({
            "name": name, "version": pin["version"], "platform": "linux/amd64",
            "index_digest": pin["index_digest"], "child_digest": child_digest,
            "config_digest": config_digest, "manifest_sha256": hashlib.sha256(child_raw).hexdigest(),
            "layers": layers,
        })
        add_public(f"metadata/{name}-index.json", index_raw, "public_manifest")
        add_public(f"metadata/{name}-child.json", child_raw, "public_manifest")
        add_public(f"metadata/{name}-config.json", config_raw, "public_manifest")

    for name, pin in pins["npm"].items():
        with urlopen(Request(pin["metadata"]), timeout=60) as response:
            registry_metadata = response.read()
        controlled_buffers[f"{name}-metadata"] = registry_metadata
        integrity = validate_npm_metadata(registry_metadata, name, pin)
        tarball = fetch(f"{name}-tarball", pin["tarball"], integrity, "sha512")
        _metadata, members = _npm_package_evidence(name, tarball, pin)
        legal_refs: list[dict[str, str]] = []
        license_refs: list[dict[str, str]] = []
        notice_refs: list[dict[str, str]] = []
        for path, role, data in members:
            add_public(path, data, role)
            ref = {"path": path, "sha256": hashlib.sha256(data).hexdigest()}
            legal_refs.append(ref)
            (notice_refs if role == "notice" else license_refs).append(ref)
        npm_packages.append({
            "name": name, "version": pin["version"], "url": pin["tarball"], "sha256": hashlib.sha256(tarball).hexdigest(),
            "integrity": integrity, "legal_members": legal_refs,
        })
        components.append({
            "supply": "playwright-npm" if name == "playwright" else "playwright-core-npm",
            "name": name, "version": pin["version"], "purl": f"pkg:npm/{name}@{pin['version']}",
            "license_expression": pin["license"], "license_files": license_refs, "notice_files": notice_refs,
            "scope": "synthetic_hosted_CI_only_not_product", "decision": "policy_allowed",
            "decision_reference": "docs/licensing/dependency-policy.md",
        })

    npm_by_name = {package["name"]: package for package in npm_packages}
    playwright, core = npm_by_name["playwright"], npm_by_name["playwright-core"]
    lock = {"name": "identity-realidp-supply", "lockfileVersion": 3, "requires": True, "packages": {"": {},
        "node_modules/playwright": {"version": playwright["version"], "resolved": playwright["url"], "integrity": playwright["integrity"], "dependencies": {"playwright-core": core["version"]}},
        "node_modules/playwright-core": {"version": core["version"], "resolved": core["url"], "integrity": core["integrity"]},
    }}
    add_public("metadata/package-lock.json", (json.dumps(lock, sort_keys=True, separators=(",", ":")) + "\n").encode(), "lock")

    private_temp = tempfile.TemporaryDirectory(prefix="identity-realidp-", dir=os.environ.get("TMPDIR"))
    private_root = Path(private_temp.name)
    container_names: list[str] = []
    created_containers: list[str] = []
    syft = shutil.which("syft")
    if syft is None:
        private_temp.cleanup()
        raise GateFailure(69, "syft_binary_missing")

    def execute(argv: tuple[str, ...]) -> bytes:
        return _run(argv, private_root, controlled_buffers)

    try:
        for image_ref in image_refs.values():
            execute(("docker", "pull", "--platform", "linux/amd64", image_ref))
        for name, image_ref in image_refs.items():
            execute(("docker", "save", "--output", str(private_root / f"{name}.tar"), image_ref))
            container = f"identity-realidp-{private_root.name}-{name}"
            container_names.append(container)
            execute(("docker", "create", "--name", container, "--network", "none", "--read-only", "--entrypoint", "/__identity_never_started__", image_ref))
            created_containers.append(container)
            execute(("docker", "cp", f"{container}:/", str(private_root / f"{name}-root")))
            execute(("docker", "rm", container))
            created_containers.remove(container)
            if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                raise GateFailure(69, "container_cleanup")
            sbom_path = private_root / f"{name}.spdx.json"
            execute((syft, "scan", f"docker-archive:{private_root / (name + '.tar')}", "-o", f"spdx-json={sbom_path}"))
            if sbom_path.is_symlink() or not sbom_path.is_file():
                raise GateFailure(69, "syft_output")
            sbom_raw = sbom_path.read_bytes()
            controlled_buffers[f"sbom-{name}"] = sbom_raw
            supply_name = "pocket-id" if name == "pocket-id" else "playwright-image"
            image_components, legal_files = _syft_component_evidence(name, supply_name, sbom_raw, private_root / f"{name}-root")
            components.extend(image_components)
            for path, data in legal_files.items():
                add_public(path, data, "notice" if path.startswith("notice/") else "license")
            add_public(f"sbom/{name}.spdx.json", sbom_raw, "sbom")

        license_absent = [
            {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
            for item in components if not item["license_files"]
        ]
        notice_absent = [
            {"supply": item["supply"], "name": item["name"], "version": item["version"], "purl": item["purl"]}
            for item in components if not item["notice_files"]
        ]
        license_unreviewed = [
            {"name": item["name"], "version": item["version"], "purl": item["purl"], "license_expression": item["license_expression"]}
            for item in components if item["decision"] == "unreviewed"
        ]
        audit_report = {
            "scanner_version": "v1.57.2", "unresolved_count": 0,
            "license_absent": license_absent, "notice_absent": notice_absent,
            "license_unreviewed": license_unreviewed, "scan_scope": "squashed",
        }
        add_public("metadata/audit-report.json", (json.dumps(audit_report, sort_keys=True, separators=(",", ":")) + "\n").encode(), "audit_report")
        file_rows = [
            {"path": path, "sha256": hashlib.sha256(data).hexdigest(), "role": file_roles[path]}
            for path, data in sorted(public_files.items())
        ]
        manifest_value = {
            "schema_version": 1, "checkout_oid": checkout_oid,
            "images": images, "npm": npm_packages, "components": components, "files": file_rows,
            "audit": {"status": "pass", "unresolved_count": 0, "scan_scope": "squashed", "scanner_version": "v1.57.2"},
        }
        manifest = (json.dumps(manifest_value, sort_keys=True, separators=(",", ":")) + "\n").encode()
        validate_supply(manifest, public_files, pins)
        checksum_inputs = {**public_files, "metadata/supply.json": manifest}
        checksum_text = "".join(f"{hashlib.sha256(data).hexdigest()}  {path}\n" for path, data in sorted(checksum_inputs.items())).encode("ascii")
        artifact_path = private_root / "supply-evidence.tar"
        with tarfile.open(artifact_path, mode="w:") as archive:
            archive_members = {**public_files, "metadata/supply.json": manifest, "SHA256SUMS": checksum_text}
            for path, data in sorted(archive_members.items()):
                safe = _safe_relative_path(path, "supply_archive_path")
                member = tarfile.TarInfo(safe)
                member.size = len(data)
                member.mode = 0o644
                member.mtime = 0
                member.uid = member.gid = 0
                member.uname = member.gname = ""
                archive.addfile(member, io.BytesIO(data))
        archive_raw = artifact_path.read_bytes()

        def cleanup_readback() -> dict[str, Any]:
            remaining = []
            for container in container_names:
                if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                    remaining.append(container)
            private_temp.cleanup()
            # Images declaring volumes are rejected before Docker create; no volume command is issued.
            return {"containers": remaining, "volumes": [], "private_root_exists": private_root.exists()}

        released = release_artifact({"supply-evidence.tar": artifact_path}, controlled_buffers, registry_tokens + [os.urandom(32) for _ in range(3)], cleanup_readback)
    finally:
        for container in reversed(created_containers):
            execute(("docker", "rm", container))
            if execute(("docker", "ps", "-aq", "--filter", f"name={container}")).strip():
                raise GateFailure(69, "container_cleanup")
        private_temp.cleanup()

    if released != [".ci-evidence/identity-realidp-supply/supply-evidence.tar"]:
        raise GateFailure(69, "artifact_allowlist")
    destination = root / released[0]
    current = root
    for part in PurePosixPath(released[0]).parts[:-1]:
        current = current / part
        if current.is_symlink():
            raise GateFailure(69, "artifact_destination")
    if destination.exists() or destination.is_symlink():
        raise GateFailure(69, "artifact_destination_exists")
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(archive_raw)
    destination.chmod(0o600)
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=("supply", "verify"))
    parser.add_argument("--root", type=Path)
    args = parser.parse_args(argv)
    env = dict(os.environ)
    try:
        if args.command == "verify":
            if args.root is None:
                raise GateFailure(65, "verify_arguments")
            verify_supply_root(args.root, read_env_pins(env))
            return 0
        if args.root is not None:
            raise GateFailure(65, "supply_arguments")
        if re.fullmatch(r"(?:[0-9a-f]{40}|[0-9a-f]{64})", env.get("GITHUB_SHA", "")) is None:
            raise GateFailure(65, "checkout_oid")
        return run_supply(read_env_pins(env), env["GITHUB_SHA"], Path(__file__).resolve().parents[2])
    except GateFailure as error:
        print("E_INPUT_INVALID" if error.code == 65 else "E_NOT_AUTHORIZED", file=sys.stderr)
        print(f"gate_failure_owner={error.owner}", file=sys.stderr)
        return error.code
    except EvidenceError as error:
        print("E_INPUT_INVALID", file=sys.stderr)
        print(f"evidence_error_code={error.code}", file=sys.stderr)
        frame = error.__traceback__
        if frame is not None:
            while frame.tb_next is not None:
                frame = frame.tb_next
            print(f"evidence_error_location={frame.tb_frame.f_code.co_name}:{frame.tb_lineno}", file=sys.stderr)
        return 65
    except OSError as error:
        print("E_NOT_AUTHORIZED", file=sys.stderr)
        print(f"os_error={type(error).__name__} errno={error.errno}", file=sys.stderr)
        return 69
    except ValueError as error:
        print("E_NOT_AUTHORIZED", file=sys.stderr)
        frame = error.__traceback__
        if frame is not None:
            while frame.tb_next is not None:
                frame = frame.tb_next
            if frame.tb_frame.f_code.co_name == "identifier":
                local = frame.tb_frame.f_locals
                if local.get("token") in {"NONE", "NOASSERTION"}:
                    owner = "license_expression_unasserted"
                elif local.get("plus") and not local.get("allow_plus"):
                    owner = "license_expression_plus_not_allowed"
                elif local.get("exception"):
                    owner = "spdx_exception_unrecognized"
                else:
                    owner = "spdx_license_expression_invalid"
                print(f"value_error_owner={owner}", file=sys.stderr)
            if frame.tb_frame.f_code.co_name == "validate_supply_manifest":
                component = frame.tb_frame.f_locals.get("component")
                license_files = component.get("license_files") if isinstance(component, dict) else None
                if isinstance(license_files, list):
                    print(f"value_error_license_files={'present' if license_files else 'absent'}", file=sys.stderr)
            print(f"value_error_location={frame.tb_frame.f_code.co_name}:{frame.tb_lineno}", file=sys.stderr)
        return 69


if __name__ == "__main__":
    sys.exit(main())
