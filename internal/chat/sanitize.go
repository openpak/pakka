package chat

import "pakka/internal/privacy"

// Sanitize masks common personal identifiers and credentials in chat.
func Sanitize(s string) string { return privacy.Sanitize(s) }
