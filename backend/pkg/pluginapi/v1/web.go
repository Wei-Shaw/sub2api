package pluginv1

import "context"

// WebPluginCapability identifies a plugin that is exposed through the host's
// same-origin /plugins/<id>/ HTTP namespace.
const WebPluginCapability = "web.application.v1"

const (
	HostCapabilityAuth        = "host.auth.current_user.v1"
	HostCapabilityPluginStore = "host.storage.plugin_namespace.v1"
	HostCapabilityObjectStore = "host.storage.object_namespace.v1"
	HostCapabilityGateway     = "host.gateway.openai.v1"
	HostCapabilityProxy       = "host.proxy.resolve.v1"
)

// WebRequest is the transport-neutral HTTP envelope used by the WebPlugin
// bridge. Bodies are streamed as BodyChunk values so large uploads do not need
// to be buffered by the host.
type WebRequest struct {
	Method       string
	Path         string
	RawQuery     string
	Host         string
	Headers      map[string][]string
	Body         []byte
	UserID       int64
	UserRole     string
	RequestID    string
	Capabilities []string
}

// WebResponse is the complete response envelope for non-streaming handlers.
// Streaming implementations may return multiple WebResponse values through
// HandleStream.
type WebResponse struct {
	StatusCode int
	Headers    map[string][]string
	Body       []byte
}

// WebPlugin is the host-side contract for a dynamically loaded web plugin.
// Implementations must not expose a public listener; the host owns routing,
// authentication and lifecycle management.
type WebPlugin interface {
	GetInfo(context.Context) (*GetInfoResponse, error)
	Health(context.Context) (*HealthResponse, error)
	Handle(context.Context, *WebRequest) (*WebResponse, error)
}
