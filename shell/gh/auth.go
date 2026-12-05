package gh

import (
	"context"
	"fmt"
	"strings"
)

// Owner: foundation. gh auth status reports which account each forge host
// acts as, without revealing credentials. gh auth token and the commands
// that manage credentials are refused (see unsupportedCommands).

func init() {
	AddCommand(Spec{
		Path: "auth status", Short: "Display active account and authentication state",
		Long: "Display the account and authentication method each GitHub host uses in this\n" +
			"session. Credentials are held by the AgentFS host and are never displayed.",
		Args: NoArgs,
		Setup: func(f *FlagSet) Runner {
			var hostname string
			var showToken, active bool
			f.String(&hostname, "hostname", "", "", "Check only a specific hostname's auth status")
			f.Bool(&showToken, "show-token", "t", false, "Display the auth token (not supported in AgentFS)")
			f.Bool(&active, "active", "a", false, "Display the active account only")
			return func(ctx context.Context, inv *Invocation, _ []string) error {
				if showToken {
					return Unsupportedf("--show-token is not supported: credentials are never exposed to the session")
				}
				return authStatus(ctx, inv, hostname)
			}
		},
	})
}

func authStatus(ctx context.Context, inv *Invocation, hostname string) error {
	seen := map[string]bool{}
	var b strings.Builder
	failed := false
	for _, repo := range inv.forgeMounts() {
		host := repo.Host
		if seen[host] || (hostname != "" && !strings.EqualFold(hostname, host)) {
			continue
		}
		seen[host] = true
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(host + "\n")
		status, err := repo.Forge.AuthStatus(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed = true
			fmt.Fprintf(&b, "  X Failed to log in to %s using the host's credentials\n  - %s\n", host, errorText(err))
			continue
		}
		method := status.Method
		if method == "" {
			method = "host credentials"
		}
		fmt.Fprintf(&b, "  ✓ Logged in to %s account %s (AgentFS: %s)\n", host, status.Login, method)
		b.WriteString("  - Active account: true\n")
		b.WriteString("  - Git operations protocol: https\n")
		if len(status.Scopes) > 0 {
			quoted := make([]string, len(status.Scopes))
			for i, s := range status.Scopes {
				quoted[i] = "'" + s + "'"
			}
			fmt.Fprintf(&b, "  - Token scopes: %s\n", strings.Join(quoted, ", "))
		}
	}
	if len(seen) == 0 {
		if hostname != "" {
			return fmt.Errorf("You are not logged into any accounts on %s", hostname)
		}
		return &AuthError{fmt.Errorf("You are not logged into any GitHub hosts. No mounted repository is served by a GitHub provider.")}
	}
	if _, err := fmt.Fprint(inv.Stdout, b.String()); err != nil {
		return err
	}
	if failed {
		return ErrSilent
	}
	return nil
}
