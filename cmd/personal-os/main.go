package main

import (
	"flag"
	"fmt"

	"github.com/AkatukiSora/personal-os/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
	}
}
