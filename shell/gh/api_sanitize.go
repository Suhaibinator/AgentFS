package gh

import "github.com/Suhaibinator/AgentFS/internal/asciisanitize"

// sanitizeText and sanitizeJSON apply go-gh's asciisanitizer, which gh
// applies to API responses and run logs; see internal/asciisanitize.
func sanitizeText(s string) string { return asciisanitize.Text(s) }

func sanitizeJSON(data []byte) []byte { return asciisanitize.JSON(data) }
