package main

import (
	quiclink "github.com/arcships/rutis-network/link/quic"
	"github.com/arcships/rutis/go/rutis"
)

func main() { rutis.Serve(quiclink.Listen, quiclink.Dial) }
