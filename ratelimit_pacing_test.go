package agentfs_test

import "github.com/Suhaibinator/AgentFS/internal/ratelimit"

// The fake GitHub serves many writes in a row. Turn off the one-second
// gap GitHub asks for between writes, which the ratelimit tests cover.
func init() {
	ratelimit.Default.Limits = map[ratelimit.Policy]ratelimit.Limits{ratelimit.GitHub: {WriteGap: -1}}
}
