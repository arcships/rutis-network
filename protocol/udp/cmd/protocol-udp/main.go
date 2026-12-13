package main

import (
	"github.com/arcships/rutis-network/protocol/udp"
	"github.com/arcships/rutis/go/rutis"
)

func main() { rutis.Serve(udp.Plugin) }
