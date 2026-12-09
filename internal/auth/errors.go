package auth

import "errors"

var (
	ErrEmailTaken   = errors.New(" auth: email is taken")
	ErrUserNotFound = errors.New(" auth: user not found")
)
