package channel

import (
	"fmt"
	"net/http"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// Registry 根据服务器的 access.type 选择通道及现场排查器。
type Registry struct {
	creds           *CredentialResolver
	knownHosts      *KnownHostsStore
	scrubber        *redact.Scrubber
	httpClient      *http.Client
	investigateMode string
}

// NewRegistry 创建通道注册中心。
func NewRegistry(creds *CredentialResolver, knownHosts *KnownHostsStore, scrubber *redact.Scrubber, investigateMode string) *Registry {
	if investigateMode == "" {
		investigateMode = "allowlist"
	}
	return &Registry{
		creds:           creds,
		knownHosts:      knownHosts,
		scrubber:        scrubber,
		httpClient:      &http.Client{},
		investigateMode: investigateMode,
	}
}

// ForServer 根据服务器配置创建对应执行通道。
func (r *Registry) ForServer(srv inventory.Server) (Channel, error) {
	secret, err := r.creds.Resolve(srv.Access.Credential)
	if err != nil {
		return nil, err
	}
	switch srv.Access.Type {
	case "ssh":
		return NewSSHChannel(srv, secret, r.knownHosts, r.scrubber), nil
	case "opencode":
		return NewOpencodeChannel(srv, secret, r.httpClient, r.scrubber), nil
	default:
		return nil, fmt.Errorf("unsupported access type %q for server %q", srv.Access.Type, srv.Name)
	}
}

// InvestigatorForServer 返回该服务器对应的只读现场排查器。
func (r *Registry) InvestigatorForServer(srv inventory.Server) (Investigator, error) {
	switch r.investigateMode {
	case "disabled":
		return DisabledInvestigator{}, nil
	default:
		ch, err := r.ForServer(srv)
		if err != nil {
			return nil, err
		}
		_ = ch
		// M3 会在此挂载 AllowlistInvestigator；M2 阶段先返回 DisabledInvestigator 占位。
		return DisabledInvestigator{}, nil
	}
}
