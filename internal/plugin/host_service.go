package plugin

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/crypto"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// XoloHostService implements proto.XoloHostServiceServer.
// The config handed to the plugin HTTP UI for display/edit, keyed by (orgID,
// pluginName), lives in a port.PluginUIConfigStore once UseConfigStore is
// called, which the server does with the shared database; an in-memory map
// stands in for it otherwise, for one instance only. The authoritative
// per-node config lives in the pipeline graph (PluginNodeData.Config).
//
// GetSecret/SetSecret/DeleteSecret are a separate, persisted channel scoped
// per node instance (scopeID, pluginName, nodeID, key), used by plugins to
// store sensitive values (e.g. an MCP server auth token) that must never
// appear in the pipeline graph's visible JSON.
type XoloHostService struct {
	proto.UnimplementedXoloHostServiceServer
	completer         ModelCompleter
	providerStore     port.ProviderStore
	virtualModelStore port.VirtualModelStore
	secretStore       port.SecretStore
	eventEmitter      port.EventEmitter
	secretKey         string
	// configStore holds the UI config handoff when set; configs stands in
	// for it otherwise, in tests and tools, and only works on one instance.
	configStore port.PluginUIConfigStore
	// administratorSecrets writes the node secrets set from a plugin UI, and
	// authorizes those it reads.
	administratorSecrets AdministratorSecrets
	mu                   sync.RWMutex
	configs              map[string]string // key: orgID+":"+pluginName → JSON
}

// UseConfigStore keeps the plugin UI config handoff in store instead of in
// memory, so every instance sharing the database sees the same one.
func (s *XoloHostService) UseConfigStore(store port.PluginUIConfigStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.configStore = store
}

// AdministratorSecrets writes the secret of a plugin node of an organization
// for the member who set it in the UI of the plugin, nil to delete it. The
// write is held to the pipeline families the member may edit
// (port.ErrPermissionDenied otherwise), obeys the write authority of the
// pipeline that places the node (port.ErrOwnershipDenied otherwise) and is
// audited; value is in clear.
//
// AuthorizePluginNodeSecretRead holds what the UI reads to the same families
// (port.ErrPermissionDenied otherwise), whatever the write authority.
// It is implemented by service.ProvisioningService.
type AdministratorSecrets interface {
	SetPluginNodeSecret(ctx context.Context, orgID model.OrgID, userID model.UserID, families []string, pluginName, nodeID, key string, value *string) error
	AuthorizePluginNodeSecretRead(ctx context.Context, orgID model.OrgID, families []string, pluginName, nodeID string) error
}

// UseAdministratorSecrets sets the writer of the node secrets a plugin UI
// sets in the scope of an organization, which also authorizes those it reads.
// Without one both are refused, never made past the member's permissions or
// the write authority.
func (s *XoloHostService) UseAdministratorSecrets(writer AdministratorSecrets) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.administratorSecrets = writer
}

// writeSecretAsAdministrator writes a node secret of the organization of
// grant for its user, nil to delete it.
func (s *XoloHostService) writeSecretAsAdministrator(ctx context.Context, operation string, grant ScopeGrant, pluginName, nodeID, key string, value *string) error {
	// Checked here too, though the writer does it again: the plugin gets a
	// fixed message, whatever the reason, before any writer is needed.
	if err := port.ValidateSecretKey(grant.OrgID, pluginName, nodeID, key); err != nil {
		return status.Error(codes.InvalidArgument, "scope, plugin, node and key are required")
	}
	s.mu.RLock()
	writer := s.administratorSecrets
	s.mu.RUnlock()
	if writer == nil {
		return status.Error(codes.Unavailable, "secret store not configured")
	}
	err := writer.SetPluginNodeSecret(ctx, model.OrgID(grant.OrgID), model.UserID(grant.UserID), grant.PipelineFamilies, pluginName, nodeID, key, value)
	return administratorSecretStatus(ctx, operation, err, grant.OrgID, pluginName, nodeID, key)
}

// authorizeSecretReadAsAdministrator refuses a node secret of the organization
// of grant to a user who may not edit the pipeline that places the node.
func (s *XoloHostService) authorizeSecretReadAsAdministrator(ctx context.Context, grant ScopeGrant, pluginName, nodeID, key string) error {
	if err := port.ValidateSecretKey(grant.OrgID, pluginName, nodeID, key); err != nil {
		return status.Error(codes.InvalidArgument, "scope, plugin, node and key are required")
	}
	s.mu.RLock()
	authorizer := s.administratorSecrets
	s.mu.RUnlock()
	if authorizer == nil {
		return status.Error(codes.Unavailable, "secret store not configured")
	}
	err := authorizer.AuthorizePluginNodeSecretRead(ctx, model.OrgID(grant.OrgID), grant.PipelineFamilies, pluginName, nodeID)
	return administratorSecretStatus(ctx, "get", err, grant.OrgID, pluginName, nodeID, key)
}

// administratorSecretStatus is what a plugin UI is told of err: a fixed
// message for each reason, and the cause of an unexpected one goes to the log.
func administratorSecretStatus(ctx context.Context, operation string, err error, orgID, pluginName, nodeID, key string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, port.ErrPermissionDenied):
		return status.Error(codes.PermissionDenied, "the member may not edit the pipeline that places this node")
	case errors.Is(err, port.ErrOwnershipDenied):
		return status.Error(codes.PermissionDenied, "the secrets of this pipeline are managed by the control plane")
	case errors.Is(err, port.ErrInvalid):
		return status.Error(codes.InvalidArgument, "the key or the value of the secret is not accepted")
	case errors.Is(err, port.ErrResourceDeleted):
		return status.Error(codes.FailedPrecondition, "the organization or its tenant is being deleted")
	case errors.Is(err, port.ErrNotFound):
		return status.Error(codes.FailedPrecondition, "the organization was not found")
	default:
		logSecretFailure(ctx, operation, err, orgID, pluginName, nodeID, key)
		return status.Error(codes.Internal, "secret operation failed")
	}
}

func (s *XoloHostService) uiConfigStore() port.PluginUIConfigStore {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.configStore
}

// NewXoloHostService creates an XoloHostService.
func NewXoloHostService(
	providerStore port.ProviderStore,
	virtualModelStore port.VirtualModelStore,
	secretStore port.SecretStore,
	eventEmitter port.EventEmitter,
	secretKey string,
) *XoloHostService {
	return &XoloHostService{
		providerStore:     providerStore,
		virtualModelStore: virtualModelStore,
		secretStore:       secretStore,
		eventEmitter:      eventEmitter,
		secretKey:         secretKey,
		configs:           make(map[string]string),
	}
}

// ModelCompleter runs a chat completion against a model of an org on behalf
// of a plugin. It is implemented by the pipeline hook adapter, which resolves
// virtual models the same way a proxied request would.
type ModelCompleter interface {
	Complete(ctx context.Context, req ModelCompletionRequest) (*ModelCompletionResult, error)
}

// ModelCompletionRequest is the host-side form of HostChatCompletionRequest.
type ModelCompletionRequest struct {
	OrgID     model.OrgID
	UserID    model.UserID
	ProxyName string
	// Access is the access of the request the plugin serves, which the model
	// and those it resolves to are held to; nil holds them to none.
	Access       pipeline.ModelAccess
	Messages     []ChatMessage
	Temperature  *float64
	MaxTokens    *int
	JSONResponse bool
}

// ChatMessage is a plain role/content pair.
type ChatMessage struct {
	Role    string
	Content string
}

// ModelCompletionResult is what the model answered.
//
// ResolvedModel is the real model name that answered the call: for a fallback
// chain, the candidate that actually served it. Only the name is reported, not
// the internal LLMModelID, since nothing is attributed or recorded on this
// path.
type ModelCompletionResult struct {
	Content          string
	PromptTokens     int64
	CompletionTokens int64
	ResolvedModel    string
}

// SetModelCompleter enables the ChatCompletion RPC. Without it the RPC answers
// Unavailable, which plugins must treat as "no model access on this host".
func (s *XoloHostService) SetModelCompleter(c ModelCompleter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completer = c
}

// ChatCompletion calls a model of the org for a plugin, with no access check:
// the host serves each plugin through pluginBoundHostService, which holds it to
// the access of the call it serves.
func (s *XoloHostService) ChatCompletion(ctx context.Context, req *proto.HostChatCompletionRequest) (*proto.HostChatCompletionResponse, error) {
	return s.chatCompletion(ctx, req, nil)
}

// chatCompletion calls a model of the org for a plugin, the model and those it
// resolves to held to access when it is not nil.
func (s *XoloHostService) chatCompletion(ctx context.Context, req *proto.HostChatCompletionRequest, access pipeline.ModelAccess) (*proto.HostChatCompletionResponse, error) {
	s.mu.RLock()
	completer := s.completer
	s.mu.RUnlock()
	if completer == nil {
		return nil, status.Error(codes.Unavailable, "chat completion is not available on this host")
	}
	if req.GetOrgId() == "" || req.GetModel() == "" {
		return nil, status.Error(codes.InvalidArgument, "org_id and model are required")
	}
	if len(req.GetMessages()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "at least one message is required")
	}

	mreq := ModelCompletionRequest{
		OrgID:        model.OrgID(req.OrgId),
		UserID:       model.UserID(req.UserId),
		ProxyName:    req.Model,
		Access:       access,
		JSONResponse: req.JsonResponse,
	}
	for _, m := range req.Messages {
		mreq.Messages = append(mreq.Messages, ChatMessage{Role: m.Role, Content: m.Content})
	}
	if req.Temperature > 0 {
		t := req.Temperature
		mreq.Temperature = &t
	}
	if req.MaxTokens > 0 {
		n := int(req.MaxTokens)
		mreq.MaxTokens = &n
	}

	res, err := completer.Complete(ctx, mreq)
	if err != nil {
		slog.WarnContext(ctx, "host service: chat completion failed", slog.String("model", req.Model), slog.Any("error", err))
		// A model of another kind is the plugin's configuration mistake: a
		// retry would fail the same way.
		if errors.Is(err, model.ErrNotAConversationModel) {
			return nil, status.Errorf(codes.InvalidArgument, "chat completion: %v", err)
		}
		// A model the request may not use: the same answer as for one that
		// does not exist, so that a plugin learns nothing of the models
		// withheld from it.
		var denied *pipeline.ModelAccessError
		if errors.As(err, &denied) {
			return nil, status.Errorf(codes.NotFound, "chat completion: model %q not available", req.Model)
		}
		return nil, status.Errorf(codes.Internal, "chat completion: %v", err)
	}
	return &proto.HostChatCompletionResponse{
		Content:          res.Content,
		PromptTokens:     res.PromptTokens,
		CompletionTokens: res.CompletionTokens,
		ResolvedModel:    res.ResolvedModel,
	}, nil
}

func (s *XoloHostService) configKey(orgID, pluginName string) string {
	return orgID + ":" + pluginName
}

// GetConfig returns the config seeded for the plugin UI (defaults to "{}").
func (s *XoloHostService) GetConfig(ctx context.Context, req *proto.GetConfigRequest) (*proto.GetConfigResponse, error) {
	cfg, err := s.ReadConfig(ctx, req.OrgId, req.PluginName)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "read config: %v", err)
	}
	return &proto.GetConfigResponse{ConfigJson: cfg}, nil
}

// SaveConfig stores the plugin config so the editor can read it back.
func (s *XoloHostService) SaveConfig(ctx context.Context, req *proto.SaveConfigRequest) (*proto.SaveConfigResponse, error) {
	if err := s.SeedConfig(ctx, req.OrgId, req.PluginName, req.ConfigJson); err != nil {
		return nil, status.Errorf(codes.Internal, "save config: %v", err)
	}
	slog.Debug("host service: config saved", slog.String("plugin", req.PluginName))
	return &proto.SaveConfigResponse{}, nil
}

// SeedConfig stores the config handed to the plugin UI (called before opening
// it, and by the plugin UI when it saves).
func (s *XoloHostService) SeedConfig(ctx context.Context, orgID, pluginName, configJSON string) error {
	if store := s.uiConfigStore(); store != nil {
		return store.SavePluginUIConfig(ctx, orgID, pluginName, configJSON)
	}
	s.mu.Lock()
	s.configs[s.configKey(orgID, pluginName)] = configJSON
	s.mu.Unlock()
	return nil
}

// ReadConfig retrieves the stored config, "{}" when there is none (called
// after the plugin UI saves).
func (s *XoloHostService) ReadConfig(ctx context.Context, orgID, pluginName string) (string, error) {
	var cfg string
	if store := s.uiConfigStore(); store != nil {
		stored, err := store.GetPluginUIConfig(ctx, orgID, pluginName)
		if err != nil {
			return "", err
		}
		cfg = stored
	} else {
		s.mu.RLock()
		cfg = s.configs[s.configKey(orgID, pluginName)]
		s.mu.RUnlock()
	}
	if cfg == "" {
		return "{}", nil
	}
	return cfg, nil
}

// ListModels lists the completion models and virtual models of the org, with
// no access check: see ChatCompletion.
func (s *XoloHostService) ListModels(ctx context.Context, req *proto.ListModelsForOrgRequest) (*proto.ListModelsForOrgResponse, error) {
	return s.listModels(ctx, req, nil)
}

// listModels lists the completion models and virtual models of the org, those
// access lets through when it is not nil: the models a plugin may call.
func (s *XoloHostService) listModels(ctx context.Context, req *proto.ListModelsForOrgRequest, access pipeline.ModelAccess) (*proto.ListModelsForOrgResponse, error) {
	resp, err := s.listOrgModels(ctx, req)
	if err != nil || access == nil {
		return resp, err
	}
	allowed := make([]*proto.ModelInfo, 0, len(resp.Models))
	for _, m := range resp.Models {
		// A model whose access could not be checked is left out, and the
		// others still listed: the plugin is never offered a model it may
		// not call, and one failed lookup does not hide them all.
		ok, err := access.CanUse(ctx, m.ProxyName)
		if err != nil {
			slog.WarnContext(ctx, "host service: could not check a model a plugin may call", slog.String("model", m.ProxyName), slog.Any("error", err))
			continue
		}
		if ok {
			allowed = append(allowed, m)
		}
	}
	return &proto.ListModelsForOrgResponse{Models: allowed}, nil
}

func (s *XoloHostService) listOrgModels(ctx context.Context, req *proto.ListModelsForOrgRequest) (*proto.ListModelsForOrgResponse, error) {
	if s.providerStore == nil {
		return &proto.ListModelsForOrgResponse{}, nil
	}
	orgID := model.OrgID(req.OrgId)
	models, err := s.providerStore.ListEnabledLLMModels(ctx, orgID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list models: %v", err)
	}
	protoModels := make([]*proto.ModelInfo, 0, len(models))
	for _, m := range models {
		// A plugin calls models through ChatCompletion, which only a
		// completion model answers.
		if m.Kind() != model.ModelKindCompletion {
			continue
		}
		caps := m.Capabilities()
		protoModels = append(protoModels, &proto.ModelInfo{
			ProxyName:                  m.ProxyName(),
			RealModel:                  m.RealModel(),
			ProviderId:                 string(m.ProviderID()),
			PromptCostPer_1KTokens:     float64(m.PromptCostPer1KTokens()),
			CompletionCostPer_1KTokens: float64(m.CompletionCostPer1KTokens()),
			TokenLimit:                 m.ContextWindow(),
			IsVirtual:                  m.IsVirtual(),
			ContextLength:              m.ContextWindow(),
			SupportsVision:             caps.Vision,
			SupportsReasoning:          caps.Reasoning,
			ActiveParamsBillions:       float32(m.ActiveParams()) / 1e9,
		})
	}
	if s.virtualModelStore != nil {
		virtualModels, err := s.virtualModelStore.ListVirtualModels(ctx, orgID)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "list virtual models: %v", err)
		}
		for _, vm := range virtualModels {
			protoModels = append(protoModels, &proto.ModelInfo{
				ProxyName: vm.Name(),
				IsVirtual: true,
			})
		}
	}
	return &proto.ListModelsForOrgResponse{Models: protoModels}, nil
}

// logSecretFailure records on the host the cause that the plugin never sees.
// It identifies the secret by its owner and key only: never log the value or
// its ciphertext.
func logSecretFailure(ctx context.Context, operation string, err error, scopeID, pluginName, nodeID, key string) {
	slog.ErrorContext(ctx, "host service: secret operation failed",
		slog.String("operation", operation),
		slog.String("scope", scopeID),
		slog.String("plugin", pluginName),
		slog.String("node", nodeID),
		slog.String("key", key),
		slog.Any("error", err),
	)
}

// GetSecret returns the decrypted secret value for (scopeID, pluginName, nodeID, key).
func (s *XoloHostService) GetSecret(ctx context.Context, req *proto.GetSecretRequest) (*proto.GetSecretResponse, error) {
	if err := port.ValidateSecretKey(req.GetScopeId(), req.GetPluginName(), req.GetNodeId(), req.GetKey()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "scope, plugin, node and key are required")
	}
	if s.secretStore == nil {
		return &proto.GetSecretResponse{Found: false}, nil
	}
	encrypted, found, err := s.secretStore.GetSecret(ctx, req.ScopeId, req.PluginName, req.NodeId, req.Key)
	if err != nil {
		logSecretFailure(ctx, "get", err, req.ScopeId, req.PluginName, req.NodeId, req.Key)
		return nil, status.Error(codes.Internal, "secret operation failed")
	}
	if !found {
		return &proto.GetSecretResponse{Found: false}, nil
	}
	value, err := crypto.Decrypt(s.secretKey, encrypted)
	if err != nil {
		logSecretFailure(ctx, "decrypt", err, req.ScopeId, req.PluginName, req.NodeId, req.Key)
		return nil, status.Error(codes.Internal, "secret operation failed")
	}
	return &proto.GetSecretResponse{Value: value, Found: true}, nil
}

// SetSecret encrypts and persists value for (scopeID, pluginName, nodeID, key).
func (s *XoloHostService) SetSecret(ctx context.Context, req *proto.SetSecretRequest) (*proto.SetSecretResponse, error) {
	if err := port.ValidateSecretKey(req.GetScopeId(), req.GetPluginName(), req.GetNodeId(), req.GetKey()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "scope, plugin, node and key are required")
	}
	if s.secretStore == nil {
		return nil, status.Error(codes.Unavailable, "secret store not configured")
	}
	encrypted, err := crypto.Encrypt(s.secretKey, req.Value)
	if err != nil {
		logSecretFailure(ctx, "encrypt", err, req.ScopeId, req.PluginName, req.NodeId, req.Key)
		return nil, status.Error(codes.Internal, "secret operation failed")
	}
	if err := s.secretStore.SetSecret(ctx, req.ScopeId, req.PluginName, req.NodeId, req.Key, encrypted); err != nil {
		logSecretFailure(ctx, "set", err, req.ScopeId, req.PluginName, req.NodeId, req.Key)
		return nil, status.Error(codes.Internal, "secret operation failed")
	}
	return &proto.SetSecretResponse{}, nil
}

// EmitEvent records an event emitted by a plugin. The source is forced to the
// plugin name and the type is namespaced under "plugin.<name>." so a plugin can
// never impersonate a platform event.
func (s *XoloHostService) EmitEvent(ctx context.Context, req *proto.EmitEventRequest) (*proto.EmitEventResponse, error) {
	if s.eventEmitter == nil {
		return &proto.EmitEventResponse{}, nil
	}

	pluginName := req.PluginName
	if pluginName == "" {
		pluginName = "plugin"
	}

	eventType := req.Type
	prefix := "plugin." + pluginName + "."
	if !strings.HasPrefix(eventType, prefix) {
		eventType = prefix + eventType
	}

	severity := model.EventSeverity(req.Severity)
	switch severity {
	case model.SeverityInfo, model.SeverityWarning, model.SeverityError:
	default:
		severity = model.SeverityInfo
	}

	opts := []model.EventOption{
		model.WithEventOrg(model.OrgID(req.OrgId)),
		model.WithEventSeverity(severity),
		model.WithEventMessage(req.Message),
		model.WithEventAttributes(req.Attributes),
	}
	if req.UserId != "" {
		opts = append(opts, model.WithEventUser(model.UserID(req.UserId)))
	}

	s.eventEmitter.Emit(ctx, model.NewEvent(pluginName, eventType, opts...))
	return &proto.EmitEventResponse{}, nil
}

// DeleteSecret removes the secret for (scopeID, pluginName, nodeID, key).
func (s *XoloHostService) DeleteSecret(ctx context.Context, req *proto.DeleteSecretRequest) (*proto.DeleteSecretResponse, error) {
	if err := port.ValidateSecretKey(req.GetScopeId(), req.GetPluginName(), req.GetNodeId(), req.GetKey()); err != nil {
		return nil, status.Error(codes.InvalidArgument, "scope, plugin, node and key are required")
	}
	if s.secretStore == nil {
		return &proto.DeleteSecretResponse{}, nil
	}
	if err := s.secretStore.DeleteSecret(ctx, req.ScopeId, req.PluginName, req.NodeId, req.Key); err != nil {
		logSecretFailure(ctx, "delete", err, req.ScopeId, req.PluginName, req.NodeId, req.Key)
		return nil, status.Error(codes.Internal, "secret operation failed")
	}
	return &proto.DeleteSecretResponse{}, nil
}
