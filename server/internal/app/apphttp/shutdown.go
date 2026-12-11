package apphttp

import (
	"context"
	"errors"
	"net/http"
)

func ShutdownHTTP(ctx context.Context, srv *http.Server) error {
	if err := srv.Shutdown(ctx); err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}
