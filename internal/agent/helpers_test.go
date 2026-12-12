package agent

import (
	"context"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

type nopController struct{}

func (nopController) Start(context.Context) (lifecycle.Outcome, error) {
	return lifecycle.Outcome{}, nil
}
func (nopController) Stop(context.Context) (lifecycle.Outcome, error) {
	return lifecycle.Outcome{}, nil
}
func (nopController) Status() lifecycle.Snapshot { return lifecycle.Snapshot{} }
