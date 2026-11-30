package cloudflared

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/arcships/rutis/go/rutis"
)

// The v0.23 SDK exposes the instance scope but keeps the manifest row id
// (rows.load descriptor id) private. Fail closed if that representation changes.
func claimRowID(ctx *rutis.Ctx) (string, error) {
	row := reflect.ValueOf(ctx).Elem().FieldByName("row")
	if row.Kind() != reflect.Pointer || row.IsNil() || row.Elem().Kind() != reflect.Struct {
		return "", errors.New("missing host row descriptor")
	}
	id := row.Elem().FieldByName("name")
	if id.Kind() != reflect.String || id.String() == "" {
		return "", errors.New("missing host row id")
	}
	b, err := json.Marshal(struct {
		ID    string
		Scope []rutis.Scope
	}{id.String(), ctx.Scope()})
	return string(b), err
}

// Bind the strongest claim contract this TCP control provides. Old controls
// retain their explicit-release or stopped-row contract.
func bindTCPLease(row *rutis.Ctx, service string) (*tcpLease, error) {
	var lease tcpLease
	if err := row.Use(service, &lease); err != nil {
		return nil, nil
	}
	var managed struct {
		ClaimForRow func(context.Context, string, string, string, map[string]any, func(context.Context) (bool, error)) error
	}
	if err := row.Use(service, &managed); err == nil {
		id, err := claimRowID(row)
		if err != nil {
			return nil, err
		}
		alive := func(context.Context) (bool, error) { return row.Err() == nil, nil }
		lease.Claim = func(ctx context.Context, token, role string, patch map[string]any) error {
			return managed.ClaimForRow(ctx, id, token, role, patch, alive)
		}
	}
	return &lease, nil
}
