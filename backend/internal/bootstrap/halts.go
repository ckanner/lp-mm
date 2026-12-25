package bootstrap

import "time"

const (
	// orphan ends what a request has left behind on a line that fell silent. Its locks
	// would stop a halt. No request of a site lasts this long.
	orphan = "10s"
	// farewell is how long the end of a process waits for its connections.
	farewell = 3 * time.Second
)

// parted closes all pools. A line that has fallen silent does not keep a process that is
// leaving.
func parted(pools []localDB) {
	done := make(chan struct{})
	go func() {
		for _, p := range pools {
			p.Close()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(farewell):
	}
}
