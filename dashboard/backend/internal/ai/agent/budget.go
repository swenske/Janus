package agent

import (
	"encoding/json"
	"os"
	"sync"
	"time"

	"github.com/swenske/Janus/dashboard/backend/internal/ai/settings"
)

// Budget counts each account's tokens a day (UTC), kept in a file: a
// restart doesn't give a new day's worth.
type Budget struct {
	path string
	mu   sync.Mutex
	Day  string           `json:"day"`
	Used map[string]int64 `json:"used"`
}

// OpenBudget reads path (absent: nothing used).
func OpenBudget(path string) *Budget {
	b := &Budget{path: path, Used: map[string]int64{}}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, b)
		if b.Used == nil {
			b.Used = map[string]int64{}
		}
	}
	return b
}

func (b *Budget) roll(now time.Time) {
	if d := now.UTC().Format("2006-01-02"); d != b.Day {
		b.Day, b.Used = d, map[string]int64{}
	}
}

// Used is account's tokens today.
func (b *Budget) UsedToday(account string, now time.Time) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	return b.Used[account]
}

// Left says whether account may still spend (limit 0: no limit).
func (b *Budget) Left(account string, limit int64, now time.Time) bool {
	return limit <= 0 || b.UsedToday(account, now) < limit
}

// Add counts n tokens.
func (b *Budget) Add(account string, n int64, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll(now)
	b.Used[account] += n
	if raw, err := json.Marshal(b); err == nil && b.path != "" {
		_ = settings.WriteDurable(b.path, raw)
	}
}
