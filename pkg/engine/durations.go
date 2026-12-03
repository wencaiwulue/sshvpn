package engine

import "time"

// mirror pkg/ssh's dial timings so engine does not depend on its internals
const (
	sshDialTimeout   = 10 * time.Second
	sshKeepAliveTime = 60 * time.Second
)
