package deviceregistry

import (
	"context"
	"errors"

	"device-gateway/internal/config"
)

var ErrAccountBindingMismatch = errors.New("account device binding mismatch")
var ErrOwnershipVerificationUnavailable = errors.New("ownership verification unavailable")

// AccountBindingVerifier is a separate authority from the device registry.
// Consumer owns personal bindings in its own database; resolving a platform
// device or possessing the Gateway registry DSN never establishes ownership.
type AccountBindingVerifier interface {
	VerifyAccountBinding(context.Context, config.Binding, string) error
}
