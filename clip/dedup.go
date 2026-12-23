package clip

import "time"

// DefaultDedupWindow is how long an identical clip is treated as a duplicate.
//
// Why a time window instead of "remember the last hash forever":
//
//   - Android's ContentObserver routinely fires two or three times for a single
//     screenshot, usually within a few hundred milliseconds. Those must collapse
//     into one clipboard write.
//   - But a permanent "same as last" rule would silently drop a legitimate
//     re-copy. Copy A on the phone, paste it, copy something else on the laptop,
//     copy A on the phone again: the user expects A to arrive.
//
// A few seconds covers the first case and leaves the second one alone.
const DefaultDedupWindow = 3 * time.Second

// Deduper suppresses identical clips that arrive within a short window.
//
// It is NOT safe for concurrent use. Service serialises access with its own
// mutex, because "check for duplicate, write, then remember" has to be one
// atomic step anyway; locking here as well would only hide that requirement.
type Deduper struct {
	window time.Duration
	now    func() time.Time // injectable so tests do not need to sleep

	lastHash string
	lastAt   time.Time
}

// NewDeduper returns a Deduper that treats repeats within window as duplicates.
func NewDeduper(window time.Duration) *Deduper {
	return &Deduper{window: window, now: time.Now}
}

// IsDuplicate reports whether hash was remembered within the window.
// It does not record anything.
func (d *Deduper) IsDuplicate(hash string) bool {
	return d.lastHash != "" &&
		hash == d.lastHash &&
		d.now().Sub(d.lastAt) < d.window
}

// Remember records hash as the most recently delivered clip.
//
// Call it only after the clip was actually written. If the write failed and we
// had already remembered the hash, the phone's retry would be dropped as a
// "duplicate" of something that never arrived.
func (d *Deduper) Remember(hash string) {
	d.lastHash = hash
	d.lastAt = d.now()
}
