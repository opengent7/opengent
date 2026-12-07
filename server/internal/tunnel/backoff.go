package tunnel

import tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"

type Backoff = tunnelstream.Backoff

func DefaultBackoff() Backoff { return tunnelstream.DefaultBackoff() }
