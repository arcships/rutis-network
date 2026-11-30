module github.com/arcships/rutis-network/link/grpc

go 1.26.0

require (
	github.com/arcships/rutis-network/link/tcp v0.1.0
	github.com/arcships/rutis/go/rutis v0.23.0
	github.com/golang-jwt/jwt/v5 v5.3.1
	go.etcd.io/bbolt v1.5.0
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/arcships/rutis-network/link/lifecycle v0.0.0-20261130001334-9cf417d2e4d2
	golang.org/x/net v0.60.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.42.0 // indirect
)

replace github.com/arcships/rutis-network/link/lifecycle => ../lifecycle
