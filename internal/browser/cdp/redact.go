package cdp

import (
	"net/url"
	"regexp"
)

var urlInMessage = regexp.MustCompile(`(?i)(?:https?|wss?)://[^\s<>"']+`)

func redactURLs(message string) string {
	return urlInMessage.ReplaceAllStringFunc(message, func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil {
			return "[URL 已隐藏]"
		}
		parsed.User = nil
		parsed.RawQuery = ""
		parsed.ForceQuery = false
		parsed.Fragment = ""
		return parsed.String()
	})
}
