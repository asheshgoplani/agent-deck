package logging

import "net/url"

// RedactedURL replaces a URL that RedactURL cannot parse into scheme and host.
const RedactedURL = "[redacted-url]"

// RedactURL returns raw reduced to scheme://host[:port] for logging.
// Userinfo, path, query and fragment are dropped because configured endpoints
// (for example HTTP MCP servers) often carry API keys there; some hosted
// servers put the key in a path segment. A value that does not parse as an
// absolute URL with a host is replaced entirely by RedactedURL, so no part of
// an unrecognised value reaches the log. The result is passed through
// SanitizeValue.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return RedactedURL
	}
	clean := url.URL{Scheme: u.Scheme, Host: u.Host}
	return SanitizeValue(clean.String())
}
