package egress

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Reserve before forwarding bytes. A crash can overcount, never reopen spent bandwidth.
// One Budget belongs to the running Link, shared by all its sessions and both directions, and by restreaming
// (internal/restream): the machine's traffic is counted once, never in a second place.
type Budget struct {
	mu      sync.Mutex
	path    string
	Month   string `json:"month"`
	Used    int64  `json:"used"`
	Day     string `json:"day,omitempty"` // UTC
	DayUsed int64  `json:"day_used,omitempty"`
	// Routes is what route connections (routes.go) used of Used this month: counted once, shown on its own.
	Routes int64            `json:"routes,omitempty"`
	Now    func() time.Time `json:"-"`
}

// Errors of ReserveDay, in the owner's words.
var (
	ErrDayUsed   = errors.New("today's limit is used")
	ErrMonthUsed = errors.New("the month's limit is used")
)

// budgets holds the one Budget of each usage file in this process. Two Budgets on one file would each save their own
// count over the other's, so browsing and restreaming would undercount what the machine sent.
var budgets = struct {
	sync.Mutex
	m map[string]*Budget
}{m: map[string]*Budget{}}

// NewBudget gives the Budget of the usage file at path: the same one to every caller in this process.
func NewBudget(path string) (*Budget, error) {
	key, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	budgets.Lock()
	defer budgets.Unlock()
	if b := budgets.m[key]; b != nil {
		return b, nil
	}
	b := &Budget{path: path, Now: time.Now}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if err = json.Unmarshal(raw, b); err != nil || b.Used < 0 || b.DayUsed < 0 || b.Routes < 0 {
			return nil, errors.New("browsing usage could not be read")
		}
	}
	budgets.m[key] = b
	return b, nil
}
func (b *Budget) Reserve(n, cap int64) error { return b.reserve(n, cap, false) }

// ReserveDay is Reserve with a cap for today (UTC) as well. Both caps count all of this Link's traffic.
func (b *Budget) ReserveDay(n, dayCap, monthCap int64) error {
	return b.reserveDay(n, dayCap, monthCap, false)
}

// reserve is Reserve, counting the bytes as a route connection's too when route is set.
func (b *Budget) reserve(n, cap int64, route bool) error {
	if cap < 0 || b.reserveDay(n, math.MaxInt64, cap, route) != nil {
		return errors.New("monthly browsing limit reached")
	}
	return nil
}

func (b *Budget) reserveDay(n, dayCap, monthCap int64, route bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll()
	over := func(used, cap int64) bool { return cap < 0 || n > cap-used || (n == 0 && used >= cap) }
	if n < 0 || over(b.Used, monthCap) {
		return ErrMonthUsed
	}
	if over(b.DayUsed, dayCap) {
		return ErrDayUsed
	}
	b.Used += n
	b.DayUsed += n
	if route {
		b.Routes += n
	}
	return b.save()
}

// Usage is what today and this month used, in bytes.
func (b *Budget) Usage() (day, month int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll()
	return b.DayUsed, b.Used
}

// RouteUsage is what route connections used this month, in bytes.
func (b *Budget) RouteUsage() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.roll()
	return b.Routes
}

// roll starts a new day or month. A clock moving back cannot reset a cap.
func (b *Budget) roll() {
	now := b.Now().UTC()
	if month := now.Format("2006-01"); month > b.Month {
		b.Month, b.Used, b.Routes = month, 0, 0
	}
	if day := now.Format("2006-01-02"); day > b.Day {
		// A file without a day comes from the previous release: all this month used may have been today.
		b.Day, b.DayUsed = day, map[bool]int64{true: b.Used, false: 0}[b.Day == ""]
	}
}

func (b *Budget) save() error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(b.path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(b.path+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(b.path+".tmp", b.path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		dir, err := os.Open(filepath.Dir(b.path))
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	}
	return nil
}
