package people

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	minPasswordLength = 12
	maxPasswordLength = 128
	// minDistinctCharacters refuses passwords like aaaaaaaaaaaa and 121212121212.
	minDistinctCharacters = 5
)

// ErrWeakPassword means a password is too easy to guess.
var ErrWeakPassword = errors.New(
	"must have 12 to 128 characters, at least 5 of them different, and not contain your email address's name")

// CheckPassword reports a password too weak for the person with this email.
// Length is what makes one hard to guess, so nothing asks for symbols.
func CheckPassword(email, password string) error {
	distinct := map[rune]struct{}{}
	for _, character := range password {
		distinct[character] = struct{}{}
	}
	length := utf8.RuneCountInString(password)
	name, _, _ := strings.Cut(NormalizeEmail(email), "@")
	if length < minPasswordLength || length > maxPasswordLength || len(distinct) < minDistinctCharacters ||
		(len(name) >= minDistinctCharacters && strings.Contains(strings.ToLower(password), name)) {
		return fmt.Errorf("password: %w", ErrWeakPassword)
	}
	return nil
}
