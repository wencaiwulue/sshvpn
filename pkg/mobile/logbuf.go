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

type ringBuf struct {
	buf          [ringSize]string
	start, count int
}

var (
	ringMu   sync.Mutex
	ring     ringBuf
	hookOnce sync.Once
)

// ringCapacity exposes the backing storage size for the bounded-memory test.
func ringCapacity() int {
	ringMu.Lock()
	defer ringMu.Unlock()
	return len(ring.buf)
}

// addLogToRing appends one timestamped entry to the ring buffer.
func addLogToRing(line string) {
	ringMu.Lock()
	defer ringMu.Unlock()
	entry := time.Now().Format("15:04:05 ") + line
	if ring.count < ringSize {
		ring.buf[(ring.start+ring.count)%ringSize] = entry
		ring.count++
		return
	}
	ring.buf[ring.start] = entry
	ring.start = (ring.start + 1) % ringSize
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
	out := make([]byte, 0, 64*ring.count)
	for i := 0; i < ring.count; i++ {
		out = append(out, ring.buf[(ring.start+i)%ringSize]...)
		out = append(out, '\n')
	}
	return string(out)
}

// SetLogLevel adjusts the capture verbosity at runtime (0=debug, 1=info,
// 2=warn, 3=error). The Logs page calls it when the user picks a level, so
// selection controls BOTH what gets captured and what gets displayed.
func SetLogLevel(level int32) {
	levels := []log.Level{log.DebugLevel, log.InfoLevel, log.WarnLevel, log.ErrorLevel}
	if level < 0 || level >= int32(len(levels)) {
		return
	}
	log.SetLevel(levels[level])
}
