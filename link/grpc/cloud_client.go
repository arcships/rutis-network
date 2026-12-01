package grpclink

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis/go/rutis"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const maxRegionCandidates = 16
const registrationInterval = 10 * time.Second

// CloudConfig selects an authorized pair through the cloud directory.
type CloudConfig struct {
	Pair         string   `json:"pair"`
	Target       string   `json:"target"`
	Region       string   `json:"region,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Load         uint32   `json:"load,omitempty"`
	BearerFile   string   `json:"bearerFile,omitempty"`
}

func (cfg CloudConfig) registration() *wire.Registration {
	return &wire.Registration{Pair: cfg.Pair, Target: cfg.Target, Region: cfg.Region, Capabilities: cfg.Capabilities, Load: cfg.Load}
}

func (c *Client) resolve(parent context.Context, conn *grpc.ClientConn) (*wire.Route, string, error) {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	bearer, err := c.directoryBearer(ctx)
	if err != nil {
		return nil, "", err
	}
	authCtx := directoryAuth(ctx, bearer)
	directory := wire.NewCloudClient(conn)
	in := c.registration()
	in.PreviousGeneration = c.previousGeneration
	if in.Region == "" {
		candidates, err := directory.Candidates(authCtx, in)
		if err != nil {
			return nil, "", err
		}
		if len(candidates.Regions) > maxRegionCandidates {
			return nil, "", status.Error(codes.FailedPrecondition, "too many regional endpoints")
		}
		if len(candidates.Regions) > 1 {
			in.Region = c.nearest(ctx, candidates.Regions)
		}
	}
	route, err := directory.Resolve(authCtx, in)
	return route, bearer, err
}

// The first successful probe includes connection setup, TLS and one HTTP/2
// round trip. Cancel the others and keep the bearer credential at the directory.
func (c *Client) nearest(parent context.Context, regions []*wire.RegionEndpoint) string {
	ctx, cancel := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancel()
	results := make(chan string, len(regions))
	for _, r := range regions {
		go func() {
			name := ""
			if validAddress(r.Address) && label(r.ServerName) && label(r.Name) {
				conn, err := c.dialTLS(ctx, r.Address, r.ServerName)
				if err == nil {
					defer conn.Close()
					if _, err := wire.NewCloudRelayClient(conn).Ping(ctx, &wire.Probe{}); err == nil {
						name = r.Name
					}
				}
			}
			results <- name
		}()
	}
	for range regions {
		select {
		case name := <-results:
			if name != "" {
				return name
			}
		case <-ctx.Done():
			return ""
		}
	}
	return ""
}

const maxDirectoryBearer = 16 << 10

var (
	errBearerUnavailable = status.Error(codes.Unavailable, "credential provider unavailable")
	errBearerWithdrawn   = status.Error(codes.Unauthenticated, "credential withdrawn")
	errInvalidBearer     = status.Error(codes.FailedPrecondition, "invalid bearer credential")
)

func (c *Client) hostBearer(ctx context.Context) (string, error) {
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	token, err := c.acquire(check, c.config.Address)
	if errors.Is(check.Err(), context.Canceled) {
		return "", check.Err()
	}
	if check.Err() != nil {
		return "", errBearerUnavailable
	}
	if err != nil {
		var remote *rutis.RemoteError
		if status.Code(err) == codes.PermissionDenied || status.Code(err) == codes.Unauthenticated ||
			(errors.As(err, &remote) && remote.Code == "credential-revoked") {
			return "", errBearerWithdrawn
		}
		return "", errBearerUnavailable
	}
	if token == "" {
		return "", errBearerWithdrawn
	}
	return token, nil
}

func (c *Client) bearerContext(ctx context.Context) (context.Context, error) {
	token, err := c.hostBearer(ctx)
	if err != nil {
		return nil, err
	}
	if !validBearer(token) {
		return nil, errInvalidBearer
	}
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token), nil
}

func (c *Client) directoryBearer(ctx context.Context) (string, error) {
	var token string
	if c.acquire != nil {
		var err error
		token, err = c.hostBearer(ctx)
		if err != nil {
			return "", err
		}
	} else if path := c.config.Cloud.BearerFile; path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", errInvalidBearer
		}
		token = strings.TrimSpace(string(data))
	} else {
		return "", nil // mTLS
	}
	if !validDirectoryBearer(token) {
		return "", errInvalidBearer
	}
	return token, nil
}

func directoryAuth(ctx context.Context, token string) context.Context {
	auth := metadata.NewOutgoingContext(ctx, nil)
	if token != "" {
		auth = metadata.AppendToOutgoingContext(auth, "authorization", "Bearer "+token)
	}
	return auth
}

// UpdateRegistration changes what the client reports at the next directory
// refresh. The established stream keeps its current pair, region and generation.
func (c *Client) UpdateRegistration(capabilities []string, load uint32) error {
	if c.config.Cloud == nil {
		return status.Error(codes.FailedPrecondition, "cloud configuration required")
	}
	in := c.config.Cloud.registration()
	in.Capabilities = slices.Clone(capabilities)
	in.Load = load
	if !validRegistration(in) {
		return status.Error(codes.InvalidArgument, "invalid registration")
	}
	c.registrationMu.Lock()
	defer c.registrationMu.Unlock()
	c.advertised = in
	return nil
}
func (c *Client) registration() *wire.Registration {
	c.registrationMu.RLock()
	defer c.registrationMu.RUnlock()
	if c.advertised != nil {
		return proto.CloneOf(c.advertised)
	}
	return c.config.Cloud.registration()
}
func (c *Client) refreshRegistration(ctx context.Context, conn *grpc.ClientConn, member *wire.Member, lastBearer string, ticks <-chan time.Time) error {
	missedProvider := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticks:
		}
		read, cancel := context.WithTimeout(ctx, 3*time.Second)
		token, err := c.directoryBearer(read)
		cancel()
		if err == errBearerUnavailable && !missedProvider && lastBearer != "" {
			// The directory still checks expiration, revocation and member identity
			// on the normal heartbeat. A second missed acquisition ends the stream.
			token = lastBearer
			missedProvider = true
		} else if err != nil {
			return err
		} else {
			missedProvider = false
		}

		call, cancel := context.WithTimeout(ctx, 3*time.Second)
		current, err := wire.NewCloudClient(conn).Register(directoryAuth(call, token), c.registration())
		cancel()
		if err == nil {
			if !proto.Equal(member, current) {
				return status.Error(codes.PermissionDenied, "member identity changed")
			}
			lastBearer = token
		} else if code := status.Code(err); code == codes.Unauthenticated || code == codes.PermissionDenied {
			return err
		} else if missedProvider {
			// Neither source could confirm this grant.
			return errBearerUnavailable
		}
	}
}
