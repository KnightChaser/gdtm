package integrity

import "regexp"

var redactionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-._~+/]+=*`),
	regexp.MustCompile(`(?i)(access_token|refresh_token|client_secret|upload_id)=([^&\s"']+)`),
	regexp.MustCompile(`https://www\.googleapis\.com/upload/drive/v3/files\?[^\s"']+`),
}

// Redact strips bearer tokens, OAuth secrets, and resumable upload session URIs from log/error strings.
func Redact(s string) string {
	out := s
	out = redactionPatterns[0].ReplaceAllString(out, "Bearer [REDACTED]")
	out = redactionPatterns[1].ReplaceAllString(out, "$1=[REDACTED]")
	out = redactionPatterns[2].ReplaceAllString(out, "https://www.googleapis.com/upload/drive/v3/files?[REDACTED]")
	return out
}
