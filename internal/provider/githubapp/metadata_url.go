package githubapp

import "net/url"

// metadataURL removes credential-bearing URL components before writing state.
func metadataURL(raw *string) *string {
	if raw == nil {
		return nil
	}
	parsed, err := url.Parse(*raw)
	if err != nil || parsed.Hostname() == "" {
		return nil
	}
	switch parsed.Scheme {
	case "https", "http", "ssh", "git":
	default:
		return nil
	}
	parsed.User = nil
	parsed.RawQuery, parsed.ForceQuery = "", false
	parsed.Fragment, parsed.RawFragment = "", ""
	value := parsed.String()
	return &value
}
