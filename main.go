package main

import (
	"context"
	"log"

	"github.com/Mumme-IT/scion-terraform-provider/internal/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
)

var version = "dev"

func main() {
	if err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address:         "registry.terraform.io/mumme-it/scion",
		ProtocolVersion: 6,
	}); err != nil {
		log.Fatal(err)
	}
}
