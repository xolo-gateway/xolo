// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/test/bufconn"
)

// recordingHost is a host service recording the capability of each call.
type recordingHost struct {
	proto.UnimplementedXoloHostServiceServer
	seen chan []string
}

func (h *recordingHost) EmitEvent(ctx context.Context, _ *proto.EmitEventRequest) (*proto.EmitEventResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	h.seen <- md.Get(CapabilityMetadataKey)
	return &proto.EmitEventResponse{}, nil
}

// emittingPlugin emits an event to the host from PreRequest, with the call's
// context or a context detached from it.
type emittingPlugin struct {
	proto.UnimplementedXoloPluginServer
	host   HostClient
	detach bool
}

func (p *emittingPlugin) PreRequest(ctx context.Context, _ *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	if p.detach {
		ctx = context.WithoutCancel(ctx)
	}
	return &proto.PreRequestOutput{Allowed: true}, p.host.EmitEvent(ctx, Event{Type: "t"})
}

func serveBuffered(t *testing.T, newServer func([]grpc.ServerOption) *grpc.Server, register func(*grpc.Server), dialOpts []grpc.DialOption) *grpc.ClientConn {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := newServer(nil)
	register(srv)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet", append(dialOpts,
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestCapabilityRoundTrip(t *testing.T) {
	host := &recordingHost{seen: make(chan []string, 1)}
	hostConn := serveBuffered(t, GRPCServerFactory(DefaultMaxMessageSize), func(s *grpc.Server) {
		proto.RegisterXoloHostServiceServer(s, host)
	}, hostDialOptions(DefaultMaxMessageSize))

	for _, detach := range []bool{false, true} {
		plugin := &emittingPlugin{host: newGRPCHostClient(hostConn), detach: detach}
		pluginConn := serveBuffered(t, pluginServerFactory(DefaultMaxMessageSize), func(s *grpc.Server) {
			proto.RegisterXoloPluginServer(s, plugin)
		}, nil)

		// The host calls the plugin with a capability.
		ctx := metadata.AppendToOutgoingContext(t.Context(), CapabilityMetadataKey, "cap-1")
		if _, err := proto.NewXoloPluginClient(pluginConn).PreRequest(ctx, &proto.PreRequestInput{}); err != nil {
			t.Fatal(err)
		}
		if got := <-host.seen; len(got) != 1 || got[0] != "cap-1" {
			t.Fatalf("detach=%v: the host received capability %v, want [cap-1]", detach, got)
		}
	}

	// A call to the host made outside any call of the host carries none.
	if err := newGRPCHostClient(hostConn).EmitEvent(t.Context(), Event{Type: "t"}); err != nil {
		t.Fatal(err)
	}
	if got := <-host.seen; len(got) != 0 {
		t.Fatalf("a call outside any call of the host carried %v", got)
	}
}

func TestRequestCapabilityFromUIHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(CapabilityHeader, "cap-ui")
	if got := capabilityFromContext(withRequestCapability(req)); got != "cap-ui" {
		t.Fatalf("got %q, want cap-ui", got)
	}
	if got := capabilityFromContext(withRequestCapability(httptest.NewRequest(http.MethodGet, "/", nil))); got != "" {
		t.Fatalf("a request without the header got %q", got)
	}
}
