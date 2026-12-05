package github

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G4 (gh api). Replace the stub with an implementation that
// issues only GET requests below the configured API root.

// APIGet implements scm.APIReader.
func (p *Provider) APIGet(ctx context.Context, req scm.APIRequest) (*scm.APIResponse, error) {
	return nil, notImplemented("REST API request")
}
