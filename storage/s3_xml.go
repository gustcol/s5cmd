package storage

import "unicode/utf8"

// xmlCanCarry reports whether a key survives a trip through XML. The encoder
// replaces a character XML cannot carry with U+FFFD, which would name a
// different object. A carriage return is left out too: a server that writes
// one back as it is turns it into a newline in the answer.
func xmlCanCarry(key string) bool {
	if !utf8.ValidString(key) {
		return false
	}
	for _, r := range key {
		switch {
		case r == '\t', r == '\n':
		case r >= 0x20 && r <= 0xD7FF:
		case r >= 0xE000 && r <= 0xFFFD:
		case r >= 0x10000:
		default:
			return false
		}
	}
	return true
}
