package mobile

import (
	"fmt"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// ringSize is the number of log lines GetLogs returns. 2000 lines of
// gVisor/SSH log noise is roughly the last few minutes of a session —
// enough to file a useful bug report, small enough for a Bundle string.
const ringSize = 2000

var (
	ringMu   sync.Mutex
	ring     = make([]string, 0, ringSize)
	hookOnce sync.Once
)

// addLogToRing appends one timestamped entry to the ring buffer.
func addLogToRing(line string) {
	ringMu.Lock()
	defer ringMu.Unlock()
	if len(ring) == ringSize {
		ring = ring[1:]
	}
	ring = append(ring, time.Now().Format("15:04:05 ")+line)
}

// AddLog appends an app-authored line to the same ring the engine's logrus
// output lands in, so GetLogs shows one interleaved timeline.
func AddLog(line string) { addLogToRing(line) }

// InstallLogHook routes every logrus entry into the ring. Idempotent:
// gomobile AAR reloads aside, repeated calls (one per NewEngine) must not
// duplicate entries.
func InstallLogHook() {
	hookOnce.Do(func() {
		log.AddHook(&ringHook{})
	})
}

type ringHook struct{}

func (h *ringHook) Fire(entry *log.Entry) error {
	addLogToRing(fmt.Sprintf("%s %s", entry.Level, entry.Message))
	return nil
}

func (h *ringHook) Levels() []log.Level { return log.AllLevels }

// joinRing renders the ring as newline-separated lines. Caller holds ringMu.
func joinRing() string {
	out := make([]byte, 0, 64*len(ring))
	for _, l := range ring {
		out = append(out, l...)
		out = append(out, '\n')
	}
	return string(out)
}
