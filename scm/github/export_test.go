package github

import "context"

// GraphQLForTest issues a fixed query, for endpoint tests.
func GraphQLForTest(p *Provider, ctx context.Context) error {
	return p.graphQL(ctx, "query Probe { viewer { login } }", nil, nil)
}
