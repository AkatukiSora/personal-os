package main

import (
	"log"
	"net/http"
	"os"

	wire "github.com/AkatukiSora/personal-os/experiments/wire"
)

func main() {
	address := os.Getenv("P_WIRE_LISTEN_ADDR")
	if address == "" {
		address = "127.0.0.1:18080"
	}
	log.Printf("P-wire local fixture listening on %s", address)
	log.Fatal(http.ListenAndServe(address, wire.NewFixtureHandler()))
}
