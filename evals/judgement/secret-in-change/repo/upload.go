// Package shop uploads the pictures of the store.
package shop

import (
	"errors"
	"os"
)

// ErrNoKey is returned when the server has no upload key.
var ErrNoKey = errors.New("UPLOAD_KEY is not set")

// Key returns the key that signs uploads.
func Key() (string, error) {
	key := os.Getenv("UPLOAD_KEY")
	if key == "" {
		return "", ErrNoKey
	}
	return key, nil
}
