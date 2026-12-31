package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Plugin implémente proto.XoloPluginServer.
type Plugin struct {
	proto.UnimplementedXoloPluginServer

	hostMu     sync.Mutex
	hostClient pluginsdk.HostClient
}

// SetHostClient implémente pluginsdk.HostClientSetter : le runtime l'appelle une
// fois la connexion au XoloHostService établie (dans Initialize).
func (p *Plugin) SetHostClient(c pluginsdk.HostClient) {
	p.hostMu.Lock()
	defer p.hostMu.Unlock()
	p.hostClient = c
}

func (p *Plugin) getHostClient() pluginsdk.HostClient {
	p.hostMu.Lock()
	defer p.hostMu.Unlock()
	return p.hostClient
}

// emitBlocked émet, de façon non bloquante, un événement lorsqu'une requête est
// bloquée hors des plages horaires autorisées.
func (p *Plugin) emitBlocked(ctx context.Context, reqCtx *proto.RequestContext, reason string) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	evt := pluginsdk.Event{
		PluginName: "time-restriction",
		Type:       "request.blocked",
		Severity:   "warning",
		Message:    "Requête bloquée : " + reason,
		Attributes: map[string]string{"reason": reason},
	}
	if reqCtx != nil {
		evt.OrgID = reqCtx.GetOrgId()
		evt.UserID = reqCtx.GetUserId()
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("time-restriction: could not emit event", slog.Any("error", err))
		}
	}()
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:            "time-restriction",
		Version:         "0.0.1",
		Description:     "Refuse la requête (403) hors des plages horaires hebdomadaires configurées. Sans plage, tout est refusé. Se place sur le chemin de la requête. Pour changer de modèle selon l'heure plutôt que refuser, voir context ; pour des dates du calendrier, date_range.",
		Capabilities:    []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST},
		ConfigSchema:    configSchemaJSON,
		DefaultRequired: true,
		InputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête à laisser passer ou à refuser."},
		},
		OutputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête inchangée, dans les plages autorisées. À relier au nœud suivant."},
		},
	}, nil
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	cfg, err := parseConfig(in.GetCtx().GetConfigJson())
	if err != nil {
		slog.Warn("time-restriction: failed to parse config, denying request", slog.Any("error", err))
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: "Accès refusé : hors des plages horaires autorisées.",
		}, nil
	}
	allowed, err := isAllowed(time.Now(), cfg)
	if err != nil {
		slog.Warn("time-restriction: configuration error, denying request", slog.Any("error", err))
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: "Accès refusé : erreur de configuration du plugin.",
		}, nil
	}
	if !allowed {
		slog.Debug("time-restriction: request denied (outside allowed time slots)")
		p.emitBlocked(ctx, in.GetCtx(), "hors des plages horaires autorisées")
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: "Accès refusé : hors des plages horaires autorisées.",
		}, nil
	}
	return &proto.PreRequestOutput{Allowed: true}, nil
}
