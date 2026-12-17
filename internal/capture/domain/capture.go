package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxBodyRunes = 8000

var (
	ErrInvalidID   = errors.New("invalid capture id")
	ErrInvalidBody = errors.New("invalid capture body")
	ErrConflict    = errors.New("capture id already has different content")
	ErrCorrupt     = errors.New("corrupt capture")
)

type ID [16]byte

type Capture struct {
	ID        ID
	Body      string
	CreatedAt time.Time
}

func New(id ID, body string) (Capture, error) {
	if id == (ID{}) {
		return Capture{}, ErrInvalidID
	}
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) || utf8.RuneCountInString(body) > MaxBodyRunes {
		return Capture{}, ErrInvalidBody
	}
	return Capture{ID: id, Body: body}, nil
}

func Restore(id ID, body string, createdAt time.Time) (Capture, error) {
	capture, err := New(id, body)
	if err != nil || createdAt.IsZero() {
		return Capture{}, ErrCorrupt
	}
	capture.CreatedAt = createdAt
	return capture, nil
}
