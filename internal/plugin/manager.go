package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// PluginEntry holds a loaded plugin's descriptor, gRPC client, and HTTP UI port.
type PluginEntry struct {
	Descriptor    *proto.PluginDescriptor
	Client        proto.XoloPluginClient
	gopClient     *goplugin.Client
	HTTPPort      uint32
	binaryPath    string
	lastRestartAt time.Time // zero if never restarted
	// capabilities are those issued to this process: the host answers it
	// only for the calls they were issued for.
	capabilities *capabilities
}

// Manager discovers and manages plugin subprocess lifecycles.
type Manager struct {
	dirs              []string
	memLimit          string        // GOMEMLIMIT value passed to plugin subprocesses, empty = no limit
	maxMessageSize    int           // bound, in bytes, of every gRPC message exchanged with a plugin
	restartCooldown   time.Duration // minimum delay between two consecutive restarts of the same plugin
	providerStore     port.ProviderStore
	virtualModelStore port.VirtualModelStore
	hostService       *XoloHostService
	mu                sync.RWMutex
	plugins           []*PluginEntry
}

// NewManager creates a Manager that will scan dir for plugin binaries. dir
// may list several directories, separated as in PATH (":" on Unix); empty
// entries are ignored.
// memLimit is passed as GOMEMLIMIT to each plugin subprocess; empty string disables it.
// maxMessageSize bounds every gRPC message exchanged with a plugin, in both
// directions; zero or less selects pluginsdk.DefaultMaxMessageSize.
// restartCooldown is the minimum interval between consecutive restarts of a given plugin.
func NewManager(
	dir string,
	memLimit string,
	maxMessageSize int,
	restartCooldown time.Duration,
	providerStore port.ProviderStore,
	virtualModelStore port.VirtualModelStore,
	secretStore port.SecretStore,
	eventEmitter port.EventEmitter,
	secretKey string,
) *Manager {
	if maxMessageSize <= 0 {
		maxMessageSize = pluginsdk.DefaultMaxMessageSize
	}
	var dirs []string
	for _, d := range filepath.SplitList(dir) {
		if d != "" {
			dirs = append(dirs, d)
		}
	}
	return &Manager{
		dirs:              dirs,
		memLimit:          memLimit,
		maxMessageSize:    maxMessageSize,
		restartCooldown:   restartCooldown,
		providerStore:     providerStore,
		virtualModelStore: virtualModelStore,
		hostService:       NewXoloHostService(providerStore, virtualModelStore, secretStore, eventEmitter, secretKey),
	}
}

// HostService returns the XoloHostService used by this manager.
// Callers can use SeedConfig/ReadConfig to sync configs with plugin UIs.
func (m *Manager) HostService() *XoloHostService { return m.hostService }

// Start scans the plugin directories, in order, and launches each plugin
// subprocess. A missing or empty directory is not an error. Individual plugin
// failures are logged as warnings and skipped. When two binaries declare the
// same plugin name, the one found first wins: the built-in plugins of a
// directory listed first cannot be replaced by a later one. A later binary
// with a taken name is stopped right after Describe, before Initialize: it
// never reaches the host service.
func (m *Manager) Start(ctx context.Context) error {
	if len(m.dirs) == 0 {
		slog.WarnContext(ctx, "no plugin directory configured, no plugins loaded")
	}
	for _, dir := range m.dirs {
		m.startDir(ctx, dir)
	}
	return nil
}

func (m *Manager) startDir(ctx context.Context, dir string) {
	entries, err := scanDir(dir)
	if err != nil {
		// Directory missing or unreadable — treat as no plugins
		slog.WarnContext(ctx, "plugin dir unavailable, no plugins loaded from it",
			slog.String("dir", dir),
			slog.Any("error", err),
		)
		return
	}

	for _, path := range entries {
		entry, err := m.loadPlugin(ctx, path, m.rejectLoadedName)
		if errors.Is(err, errNameLoaded) {
			slog.WarnContext(ctx, "plugin name already loaded from an earlier binary, skipping",
				slog.String("path", path),
				slog.Any("error", err),
			)
			continue
		}
		if err != nil {
			slog.WarnContext(ctx, "failed to load plugin, skipping",
				slog.String("path", path),
				slog.Any("error", err),
			)
			continue
		}
		m.mu.Lock()
		m.plugins = append(m.plugins, entry)
		m.mu.Unlock()
		slog.InfoContext(ctx, "plugin loaded",
			slog.String("name", entry.Descriptor.Name),
			slog.String("version", entry.Descriptor.Version),
			slog.Uint64("http_ui_port", uint64(entry.HTTPPort)),
		)
	}
}

// List returns descriptors for all successfully loaded plugins.
func (m *Manager) List() []*proto.PluginDescriptor {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*proto.PluginDescriptor, 0, len(m.plugins))
	for _, e := range m.plugins {
		out = append(out, e.Descriptor)
	}
	return out
}

// Get returns the gRPC client for a named plugin. Returns false if not found.
func (m *Manager) Get(name string) (proto.XoloPluginClient, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.plugins {
		if e.Descriptor.Name == name {
			return e.Client, true
		}
	}
	return nil, false
}

// GetOrRestart returns the gRPC client and descriptor for a named plugin.
// If the plugin process has exited, it is automatically restarted before returning.
// Returns (nil, nil, false) if the plugin is not found or cannot be restarted.
func (m *Manager) GetOrRestart(ctx context.Context, name string) (proto.XoloPluginClient, *proto.PluginDescriptor, bool) {
	m.mu.RLock()
	idx, entry := m.findEntry(name)
	if idx < 0 {
		m.mu.RUnlock()
		return nil, nil, false
	}
	if !entry.gopClient.Exited() {
		client, desc := entry.Client, entry.Descriptor
		m.mu.RUnlock()
		return client, desc, true
	}
	m.mu.RUnlock()

	// Plugin process has exited — acquire write lock and restart.
	m.mu.Lock()
	defer m.mu.Unlock()

	// Double-check: another goroutine may have already restarted it.
	idx, entry = m.findEntry(name)
	if idx < 0 {
		return nil, nil, false
	}
	if !entry.gopClient.Exited() {
		return entry.Client, entry.Descriptor, true
	}

	if m.restartCooldown > 0 && !entry.lastRestartAt.IsZero() {
		if elapsed := time.Since(entry.lastRestartAt); elapsed < m.restartCooldown {
			slog.WarnContext(ctx, "plugin restart cooldown active, skipping restart",
				slog.String("plugin", name),
				slog.Duration("remaining", m.restartCooldown-elapsed),
			)
			return nil, nil, false
		}
	}

	slog.WarnContext(ctx, "plugin process has exited, restarting",
		slog.String("plugin", name),
		slog.String("path", entry.binaryPath),
	)

	entry.gopClient.Kill() // ensure cleanup of any zombie resources
	binaryPath := entry.binaryPath

	newEntry, err := m.loadPlugin(ctx, binaryPath, nil)
	if err != nil {
		slog.ErrorContext(ctx, "failed to restart plugin",
			slog.String("plugin", name),
			slog.Any("error", err),
		)
		return nil, nil, false
	}

	newEntry.lastRestartAt = time.Now()
	m.plugins[idx] = newEntry

	slog.InfoContext(ctx, "plugin restarted successfully",
		slog.String("plugin", name),
	)

	return newEntry.Client, newEntry.Descriptor, true
}

// findEntry returns the index and entry for the named plugin, or (-1, nil) if not found.
// Must be called with m.mu held (read or write).
func (m *Manager) findEntry(name string) (int, *PluginEntry) {
	for i, e := range m.plugins {
		if e.Descriptor.Name == name {
			return i, e
		}
	}
	return -1, nil
}

// HTTPPort returns the HTTP UI port for a named plugin, or 0 if the plugin
// has no HTTP UI or is not loaded.
func (m *Manager) HTTPPort(pluginName string) uint32 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.plugins {
		if e.Descriptor.Name == pluginName {
			return e.HTTPPort
		}
	}
	return 0
}

// GrantUI returns the HTTP UI port of a named plugin and a capability scoped
// to grant, for one request relayed to that UI: the host answers the plugin's
// UI handler within grant only. release ends the request; the capability stays
// valid a short while after. The port is 0, with nothing to release, if the
// plugin has no HTTP UI or is not loaded.
func (m *Manager) GrantUI(pluginName string, grant ScopeGrant) (uint32, string, func()) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.plugins {
		if e.Descriptor.Name == pluginName && e.HTTPPort != 0 && e.capabilities != nil {
			grant.UI = true
			token, release := e.capabilities.issue(grant)
			return e.HTTPPort, token, release
		}
	}
	return 0, "", func() {}
}

// Shutdown terminates all plugin subprocesses gracefully.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.plugins {
		e.gopClient.Kill()
	}
	slog.Info("plugins stopped", slog.Int("count", len(m.plugins)))
	m.plugins = nil
}

// scanDir returns paths of executable files directly in dir (no recursion).
func scanDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		// Resolve symlinks and ensure they stay within the directory
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		absDir, _ := filepath.Abs(dir)
		absResolved, _ := filepath.Abs(resolved)
		if !isWithinDir(absResolved, absDir) {
			slog.Warn("plugin symlink escapes plugin dir, skipping", slog.String("path", path))
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || info.Mode()&0111 == 0 {
			continue // not executable
		}
		paths = append(paths, resolved)
	}
	return paths, nil
}

// currentSlogLevelInt returns the current slog default level as an int
// (matching slog.Level constants: -4=DEBUG, 0=INFO, 4=WARN, 8=ERROR).
func currentSlogLevelInt(ctx context.Context) int {
	l := slog.Default()
	switch {
	case l.Enabled(ctx, slog.LevelDebug):
		return int(slog.LevelDebug)
	case l.Enabled(ctx, slog.LevelInfo):
		return int(slog.LevelInfo)
	case l.Enabled(ctx, slog.LevelWarn):
		return int(slog.LevelWarn)
	default:
		return int(slog.LevelError)
	}
}

// slogLevelToHCLog maps the current slog default logger level to the
// equivalent hclog.Level, probing each threshold from most to least verbose.
func slogLevelToHCLog(ctx context.Context) hclog.Level {
	l := slog.Default()
	switch {
	case l.Enabled(ctx, slog.LevelDebug):
		return hclog.Debug
	case l.Enabled(ctx, slog.LevelInfo):
		return hclog.Info
	case l.Enabled(ctx, slog.LevelWarn):
		return hclog.Warn
	default:
		return hclog.Error
	}
}

func isWithinDir(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return len(rel) > 0 && rel[0] != '.'
}

// pluginEnv returns the environment of a plugin subprocess: the server's own,
// plus the settings the plugin must share with the host.
func (m *Manager) pluginEnv(ctx context.Context) []string {
	// Forward the current log level to the plugin subprocess so its slog
	// logger applies the same level without needing hclog conversion.
	env := append(os.Environ(),
		fmt.Sprintf("XOLO_LOGGER_LEVEL=%d", currentSlogLevelInt(ctx)),
		// Both sides of the plugin boundary must accept the same messages.
		fmt.Sprintf("%s=%d", pluginsdk.MaxMessageSizeEnv, m.maxMessageSize),
	)
	if m.memLimit != "" {
		env = append(env, fmt.Sprintf("GOMEMLIMIT=%s", m.memLimit))
	}
	return env
}

// errNameLoaded reports a binary whose plugin name is already loaded.
var errNameLoaded = errors.New("plugin name already loaded")

// rejectLoadedName refuses a plugin whose name is already loaded.
func (m *Manager) rejectLoadedName(desc *proto.PluginDescriptor) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if idx, _ := m.findEntry(desc.Name); idx >= 0 {
		return fmt.Errorf("%w: %s", errNameLoaded, desc.Name)
	}
	return nil
}

// loadPlugin starts the binary and describes it. accept, when not nil, sees
// the descriptor before the plugin is initialized: an error stops the plugin
// before it reaches the host service or opens its HTTP UI.
func (m *Manager) loadPlugin(ctx context.Context, binaryPath string, accept func(*proto.PluginDescriptor) error) (*PluginEntry, error) {
	pluginCmd := exec.Command(binaryPath)
	pluginCmd.Env = m.pluginEnv(ctx)
	bindToServer(pluginCmd)

	// Every call to the plugin carrying a request context hands it a
	// capability scoped to that request, the only one its host service answers.
	caps := newCapabilities()
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  pluginsdk.HandshakeConfig,
		Plugins:          pluginsdk.PluginMap,
		Cmd:              pluginCmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		GRPCDialOptions:  append(pluginsdk.GRPCDialOptions(m.maxMessageSize), grpc.WithChainUnaryInterceptor(caps.interceptor)),
		Logger: hclog.New(&hclog.LoggerOptions{
			Name:   filepath.Base(binaryPath),
			Level:  slogLevelToHCLog(ctx),
			Output: os.Stderr,
		}),
	})

	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		return nil, err
	}

	raw, err := rpcClient.Dispense(pluginsdk.PluginName)
	if err != nil {
		client.Kill()
		return nil, err
	}

	bundle, ok := raw.(*pluginsdk.PluginClientBundle)
	if !ok {
		client.Kill()
		return nil, fmt.Errorf("unexpected plugin client type: %T", raw)
	}

	grpcClient := bundle.XoloPluginClient

	desc, err := grpcClient.Describe(ctx, &proto.DescribeRequest{})
	if err != nil {
		client.Kill()
		return nil, err
	}
	if accept != nil {
		if err := accept(desc); err != nil {
			client.Kill()
			return nil, err
		}
	}

	httpPort := m.initialize(ctx, grpcClient, bundle.Broker, desc.Name, caps)

	return &PluginEntry{
		Descriptor:   desc,
		Client:       grpcClient,
		gopClient:    client,
		HTTPPort:     httpPort,
		binaryPath:   binaryPath,
		capabilities: caps,
	}, nil
}

// initialize calls Initialize on the plugin via the broker mechanism.
// Returns 0 if the plugin has no HTTP UI or if initialization fails.
func (m *Manager) initialize(ctx context.Context, client proto.XoloPluginClient, broker *goplugin.GRPCBroker, pluginName string, caps *capabilities) uint32 {
	brokerID := broker.NextId()
	// Each plugin gets the host service bound to its own name and to the
	// capabilities issued to it, so it can only reach its own data, for the
	// call it is serving.
	hostSvc := m.hostService.boundTo(pluginName, caps)

	// AcceptAndServe blocks until the plugin connects, so it must run in a goroutine.
	// We call it before client.Initialize so the listener is ready when the plugin
	// calls broker.Dial inside its Initialize handler.
	newServer := pluginsdk.GRPCServerFactory(m.maxMessageSize)
	go broker.AcceptAndServe(brokerID, func(opts []grpc.ServerOption) *grpc.Server {
		s := newServer(opts)
		proto.RegisterXoloHostServiceServer(s, hostSvc)
		return s
	})

	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	resp, err := client.Initialize(initCtx, &proto.InitializeRequest{
		HostServiceBrokerId: brokerID,
	})
	if err != nil {
		if status.Code(err) == codes.Unimplemented {
			slog.DebugContext(ctx, "plugin does not implement Initialize, no HTTP UI",
				slog.String("plugin", pluginName),
			)
		} else {
			slog.WarnContext(ctx, "plugin Initialize failed, no HTTP UI",
				slog.String("plugin", pluginName),
				slog.Any("error", err),
			)
		}
		return 0
	}

	return resp.HttpUiPort
}

// DescriptorLister lists the descriptors of the loaded plugins, as Manager
// does.
type DescriptorLister interface {
	List() []*proto.PluginDescriptor
}

// ModelResolvers returns a function naming, among the plugins lister has
// loaded, those that pick the model of a request at runtime. It returns nil
// when lister is nil.
func ModelResolvers(lister DescriptorLister) func() map[string]bool {
	if lister == nil {
		return nil
	}
	return func() map[string]bool {
		out := map[string]bool{}
		for _, d := range lister.List() {
			for _, c := range d.GetCapabilities() {
				if c == proto.PluginDescriptor_RESOLVE_MODEL {
					out[d.GetName()] = true
				}
			}
		}
		return out
	}
}
