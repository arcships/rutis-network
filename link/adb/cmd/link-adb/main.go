package main

import (
	"github.com/arcships/rutis-network/link/adb"
	"github.com/arcships/rutis/go/rutis"
)

func main() { rutis.Serve(adb.Plugin) }
