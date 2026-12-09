package agent

import "sync"

// ring is a fixed-capacity FIFO behind a mutex, with one producer and one
// consumer. When it is full a push overwrites the oldest entry.
//
// Entries are addressed by absolute position, counted from the first push, so
// a reader can peek entries, send them, and commit them later: positions the
// producer has overwritten in between are simply already gone. Such an entry
// is not lost, as it is in the reader's send, so push does not report it as
// overwritten.
//
// The ring also keeps the total size of its entries, as measured by size, so
// the shipper can flush on bytes without measuring entries again.
//
// The backing array grows with use up to the capacity, so an idle drone does
// not hold the memory of a full ring.
type ring[T any] struct {
	size func(T) int // nil: entries have no size

	mu     sync.Mutex
	buf    []T    // len(buf) == min(end, capacity)
	cap    uint64 // capacity
	start  uint64 // position of the oldest entry
	end    uint64 // position after the newest entry
	peeked uint64 // position after the newest entry peek has returned
	bytes  int    // total size of the entries
}

func newRing[T any](capacity int, size func(T) int) *ring[T] {
	return &ring[T]{cap: uint64(capacity), size: size} //nolint:gosec // G115: capacities are checked positive.
}

func (r *ring[T]) sizeOf(v T) int {
	if r.size == nil {
		return 0
	}
	return r.size(v)
}

// push adds v unless refuse, called with the number of entries and the
// capacity, says no. It reports whether v was stored and, if storing it
// overwrote an oldest entry that had not been peeked, that entry.
func (r *ring[T]) push(v T, refuse func(n, capacity uint64) bool) (stored bool, evicted T, overwrote bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refuse != nil && refuse(r.end-r.start, r.cap) {
		return false, evicted, false
	}
	if r.end-r.start == r.cap {
		evicted, overwrote = r.buf[r.start%r.cap], r.start >= r.peeked
		r.bytes -= r.sizeOf(evicted)
		r.start++
	}
	if r.end < r.cap {
		r.buf = append(r.buf, v)
	} else {
		r.buf[r.end%r.cap] = v
	}
	r.end++
	r.bytes += r.sizeOf(v)
	return true, evicted, overwrote
}

// peek appends the oldest entries to dst, without removing them, up to limit
// and while fits (nil: always) accepts the next one. It returns the position
// of the first one; pass that position plus the number of entries sent to
// commit.
func (r *ring[T]) peek(dst []T, limit int, fits func(T) bool) ([]T, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.start
	for ; p < r.end && limit > 0; p, limit = p+1, limit-1 {
		v := r.buf[p%r.cap]
		if fits != nil && !fits(v) {
			break
		}
		dst = append(dst, v)
	}
	r.peeked = max(r.peeked, p)
	return dst, r.start
}

// commit removes the entries before position upTo that are still there.
func (r *ring[T]) commit(upTo uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var zero T
	for ; r.start < upTo && r.start < r.end; r.start++ {
		i := r.start % r.cap
		r.bytes -= r.sizeOf(r.buf[i])
		r.buf[i] = zero // let the entry be collected
	}
}

// len returns the number of entries and their total size.
func (r *ring[T]) len() (n, bytes int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return int(r.end - r.start), r.bytes //nolint:gosec // G115: at most the capacity, an int.
}
