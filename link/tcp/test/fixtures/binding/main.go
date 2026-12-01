// The test host compares the two bindings on the connection that supplied them.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
)

type witness struct{}

func (*witness) Open(_ context.Context, far tcp.Far) (map[string]any, error) {
	binding := far.ChannelBinding
	if binding == nil || binding.Type != "tls-exporter" || len(binding.Data) != 32 {
		return nil, errors.New("expected a 32-byte tls-exporter binding")
	}
	if err := far.Send(binding.Data); err != nil {
		return nil, err
	}
	return map[string]any{
		"receive": func(peer []byte) error {
			if !bytes.Equal(peer, binding.Data) {
				return errors.New("peer binding differs from the local binding")
			}
			fmt.Fprintf(os.Stderr, "matched binding %x\n", peer)
			return nil
		},
		"end": func(tcp.CloseReason) {},
	}, nil
}

func main() {
	rutis.Serve(rutis.Define(rutis.Plugin[rutis.NoConfig]{
		Name:     "binding-witness",
		Provides: rutis.Provides{"rutis/sessions": rutis.MethodsOf[*witness]()},
		Apply: func(row *rutis.Ctx, _ rutis.NoConfig) error {
			row.Provide("rutis/sessions", &witness{})
			return nil
		},
	}))
}
