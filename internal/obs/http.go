package obs

import "time"

// ReadHeaderTimeout bounds how long the services' HTTP servers wait for a
// request's headers. It guards against a client that opens a connection and
// sends nothing; it is not a knob to tune, so it is not a setting.
const ReadHeaderTimeout = 10 * time.Second
