package plugin

import (
	"context"
	"log/slog"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	protobuf "google.golang.org/protobuf/proto"
)

// pluginBoundHostService serves the shared host service to a single plugin.
//
// Every plugin reaches the host over its own broker, so the host knows which
// plugin is calling: the name the plugin declared when it was loaded, unique
// among the loaded plugins. A request naming another plugin is refused, so a
// plugin only reaches its own secrets and UI config, and the events it emits
// are attributed to it whatever it declares.
//
// It does not bind the scope (organization or personal profile) of a request:
// a plugin can still name a scope it is not serving. See issue #116.
type pluginBoundHostService struct {
	*XoloHostService
	pluginName string
}

// boundTo returns the host service as served to the plugin named pluginName.
func (s *XoloHostService) boundTo(pluginName string) *pluginBoundHostService {
	return &pluginBoundHostService{XoloHostService: s, pluginName: pluginName}
}

// checkPlugin refuses a request whose plugin name is not the caller's.
func (s *pluginBoundHostService) checkPlugin(ctx context.Context, method, requested string) error {
	if requested == s.pluginName {
		return nil
	}
	slog.WarnContext(ctx, "host service: plugin named another plugin, refused",
		slog.String("method", method),
		slog.String("plugin", s.pluginName),
		slog.String("requested_plugin", requested),
	)
	return status.Error(codes.PermissionDenied, "a plugin can only reach its own data")
}

func (s *pluginBoundHostService) GetConfig(ctx context.Context, req *proto.GetConfigRequest) (*proto.GetConfigResponse, error) {
	if err := s.checkPlugin(ctx, "GetConfig", req.GetPluginName()); err != nil {
		return nil, err
	}
	return s.XoloHostService.GetConfig(ctx, req)
}

func (s *pluginBoundHostService) SaveConfig(ctx context.Context, req *proto.SaveConfigRequest) (*proto.SaveConfigResponse, error) {
	if err := s.checkPlugin(ctx, "SaveConfig", req.GetPluginName()); err != nil {
		return nil, err
	}
	return s.XoloHostService.SaveConfig(ctx, req)
}

func (s *pluginBoundHostService) GetSecret(ctx context.Context, req *proto.GetSecretRequest) (*proto.GetSecretResponse, error) {
	if err := s.checkPlugin(ctx, "GetSecret", req.GetPluginName()); err != nil {
		return nil, err
	}
	return s.XoloHostService.GetSecret(ctx, req)
}

func (s *pluginBoundHostService) SetSecret(ctx context.Context, req *proto.SetSecretRequest) (*proto.SetSecretResponse, error) {
	if err := s.checkPlugin(ctx, "SetSecret", req.GetPluginName()); err != nil {
		return nil, err
	}
	return s.XoloHostService.SetSecret(ctx, req)
}

func (s *pluginBoundHostService) DeleteSecret(ctx context.Context, req *proto.DeleteSecretRequest) (*proto.DeleteSecretResponse, error) {
	if err := s.checkPlugin(ctx, "DeleteSecret", req.GetPluginName()); err != nil {
		return nil, err
	}
	return s.XoloHostService.DeleteSecret(ctx, req)
}

// EmitEvent attributes the event to the calling plugin. An event is not
// refused for naming another plugin: the name only sets its source and type
// prefix, which are forced instead, so a plugin never loses its events and
// never impersonates another one.
func (s *pluginBoundHostService) EmitEvent(ctx context.Context, req *proto.EmitEventRequest) (*proto.EmitEventResponse, error) {
	bound := &proto.EmitEventRequest{}
	if req != nil {
		bound = protobuf.Clone(req).(*proto.EmitEventRequest)
	}
	bound.PluginName = s.pluginName
	return s.XoloHostService.EmitEvent(ctx, bound)
}
