package main

import (
	"github.com/arcships/rutis-network/protocol/mqtt"
	"github.com/arcships/rutis/go/rutis"
)

func main() { rutis.Serve(mqtt.Plugin) }
