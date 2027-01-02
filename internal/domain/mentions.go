package domain

import "regexp"

var (
	mentionPattern   = regexp.MustCompile(`@\{([^{}\r\n]{1,128})\}`)
	mentionIDPattern = regexp.MustCompile(`^agent_[0-9a-f]{32}$`)
)

func HasMention(body string) bool { return mentionPattern.MatchString(body) }

func MentionID(token string) bool { return mentionIDPattern.MatchString(token) }

// MentionTokens keeps worker preflight and authoritative entry resolution on
// the same grammar. Resolution still runs in the server's write transaction.
func MentionTokens(body string) []string {
	matches := mentionPattern.FindAllStringSubmatch(body, -1)
	tokens := make([]string, len(matches))
	for i, m := range matches {
		tokens[i] = m[1]
	}
	return tokens
}
