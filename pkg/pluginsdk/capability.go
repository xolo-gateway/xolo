// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"net/http"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// CapabilityMetadataKey is the gRPC metadata key under which the host hands a
// plugin the capability of the call it makes, and under which the plugin hands
// it back on each call to the host.
const CapabilityMetadataKey = "x-xolo-host-capability"

// CapabilityHeader is the HTTP header carrying the capability of a request
// the host relays to the plugin's UI.
const CapabilityHeader = "X-Xolo-Host-Capability"

// The host answers a plugin only while it serves a call of the host: a
// request in a pipeline (PreRequest, PostResponse, ResolveModel, ListModels,
// ListTools, CallTool, InspectToolResult) or a request to its UI. Each such
// call carries a capability naming the organization, user and secret scopes
// it concerns, and the host refuses any request outside them
// (codes.PermissionDenied), and any request without a capability.
//
// The SDK forwards the capability on its own as long as the plugin calls the
// host with the context of the call it serves, or a context derived from it.
// Work that outlives the call, such as an event emitted in a goroutine, must
// keep that context's values: use context.WithoutCancel(ctx), never
// context.Background(). The host keeps a capability valid for a short while
// after the call has returned, so that such work can finish.

type capabilityKey struct{}

func contextWithCapability(ctx context.Context, capability string) context.Context {
	if capability == "" {
		return ctx
	}
	return context.WithValue(ctx, capabilityKey{}, capability)
}

func capabilityFromContext(ctx context.Context) string {
	v, _ := ctx.Value(capabilityKey{}).(string)
	return v
}

// captureCapability keeps the capability the host sent with a call in the
// context the plugin's handler receives.
func captureCapability(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if values := md.Get(CapabilityMetadataKey); len(values) > 0 {
			ctx = contextWithCapability(ctx, values[0])
		}
	}
	return handler(ctx, req)
}

// forwardCapability hands the capability of the context back to the host.
func forwardCapability(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if capability := capabilityFromContext(ctx); capability != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, CapabilityMetadataKey, capability)
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// withRequestCapability keeps the capability of a request relayed by the host
// in its context, for the UI handler.
func withRequestCapability(r *http.Request) context.Context {
	return contextWithCapability(r.Context(), r.Header.Get(CapabilityHeader))
}

// pluginServerFactory builds the plugin's gRPC server: the server of
// GRPCServerFactory, keeping the host's capability of every call.
func pluginServerFactory(size int) func([]grpc.ServerOption) *grpc.Server {
	newServer := GRPCServerFactory(size)
	return func(opts []grpc.ServerOption) *grpc.Server {
		return newServer(append(opts, grpc.ChainUnaryInterceptor(captureCapability)))
	}
}

// hostDialOptions are the options of the plugin's connection to the host:
// those of GRPCDialOptions, forwarding the capability of every call.
func hostDialOptions(size int) []grpc.DialOption {
	return append(GRPCDialOptions(size), grpc.WithChainUnaryInterceptor(forwardCapability))
}
