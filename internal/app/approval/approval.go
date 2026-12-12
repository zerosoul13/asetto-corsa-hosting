// Package approval defines side effects emitted after hosting access decisions.
package approval

import (
	"context"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// Events receives committed hosting-approval decisions.
type Events interface {
	HostingApproved(context.Context, store.HostingRequest) error
}
