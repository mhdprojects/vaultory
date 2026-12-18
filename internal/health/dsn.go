package health

import (
	"context"
	"errors"
	"time"

	"vaultory/internal/backup/tools"
	"vaultory/internal/domain"
)

func realPing(ctx context.Context, t domain.DBTarget) (tools.Version, time.Duration, error) {
	return tools.Version{}, 0, errors.New("not implemented")
}
