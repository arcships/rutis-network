package main

import (
	"github.com/arcships/rutis-network/link/usbmuxd"
	"github.com/arcships/rutis/go/rutis"
)

func main() { rutis.Serve(usbmuxd.Plugin) }
