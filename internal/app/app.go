package app

import (
	"context"
	"fmt"

	"tailfix/internal/config"
)

func Run(ctx context.Context, cfgPath string) error {
	_, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	<-ctx.Done()
	return nil
}
