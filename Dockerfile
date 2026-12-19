FROM docker.io/library/golang:1.27.4-bookworm@sha256:8c4f7ee39e95f12739404475e5be21f2be462ddeb4470eb0f88f5edbd330a375 AS build

ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY migrations/*.go migrations/*.sql migrations/atlas.sum ./migrations/
# The commit ID is linked into the binary so startup logs identify the build.
# The image digest cannot be known inside the image, so it is not embedded.
ARG OCI_REVISION=dev
RUN mkdir -p /out/etc/personal-os /out/run/secrets/runtime /out/migrations \
    && go build -trimpath -ldflags="-s -w -X github.com/AkatukiSora/personal-os/internal/version.revision=${OCI_REVISION}" -o /out/personal-os ./cmd/personal-os

FROM gcr.io/distroless/base-debian12:nonroot@sha256:5883c320d81f76c764e114c9ab14054f037bb040907816fc9028d80d9602a7c3
ARG OCI_SOURCE=https://github.com/AkatukiSora/personal-os
ARG OCI_REVISION=dev
COPY --from=build --chown=65532:65532 /out/personal-os /personal-os
COPY --from=build /out/etc/personal-os /etc/personal-os
COPY --from=build /out/run/secrets/runtime /run/secrets/runtime
COPY --from=build /out/migrations /migrations
COPY --chown=65532:65532 LICENSE NOTICE /licenses/
COPY --chown=65532:65532 third_party_notices.json /licenses/THIRD_PARTY_NOTICES.json
USER 65532:65532
LABEL org.opencontainers.image.source=${OCI_SOURCE} \
      org.opencontainers.image.revision=${OCI_REVISION} \
      org.opencontainers.image.licenses=Apache-2.0
ENTRYPOINT ["/personal-os"]
