package fleet

import "hash/fnv"

// Key identifies an item within a drone: its boot and its seq in one stream.
type Key struct {
	BootID string
	Seq    int64
}

// slot is a key as remembered: the boot ID hashed to 64 bits, so a drone's
// thousands of keys take 16 bytes each and hold no strings alive. Two boot
// IDs colliding within one drone's recent keys is vanishingly unlikely.
type slot struct {
	boot uint64
	seq  int64
}

func slotOf(k Key) slot {
	h := fnv.New64a()
	_, _ = h.Write([]byte(k.BootID))
	return slot{h.Sum64(), k.Seq}
}

// recentKeys is an LRU set of at most n keys: a key seen again counts as
// seen now, and the key seen longest ago is forgotten first. The keys sit in
// a slice, linked by index from the most to the least recently seen, so a
// sighting allocates nothing once the set is full. It grows as keys arrive,
// so a quiet drone costs little.
type recentKeys struct {
	n          int
	nodes      []lruNode
	head, tail int32 // most and least recently seen; -1 when empty
	index      map[slot]int32
}

type lruNode struct {
	key        slot
	prev, next int32 // towards head, towards tail; -1 at the ends
}

func newRecentKeys(n int) *recentKeys {
	return &recentKeys{n: n, head: -1, tail: -1, index: make(map[slot]int32)}
}

// see records a sighting of k and reports whether k was remembered already.
func (r *recentKeys) see(k Key) bool {
	s := slotOf(k)
	if i, ok := r.index[s]; ok {
		r.unlink(i)
		r.pushFront(i)
		return true
	}
	var i int32
	if len(r.nodes) < r.n {
		i = int32(len(r.nodes)) //nolint:gosec // n fits in int32
		r.nodes = append(r.nodes, lruNode{})
	} else { // full: reuse the least recently seen key's node
		i = r.tail
		delete(r.index, r.nodes[i].key)
		r.unlink(i)
	}
	r.nodes[i].key = s
	r.index[s] = i
	r.pushFront(i)
	return false
}

// contains reports whether k is remembered, without counting a sighting.
func (r *recentKeys) contains(k Key) bool {
	_, ok := r.index[slotOf(k)]
	return ok
}

func (r *recentKeys) unlink(i int32) {
	n := &r.nodes[i]
	if n.prev >= 0 {
		r.nodes[n.prev].next = n.next
	} else {
		r.head = n.next
	}
	if n.next >= 0 {
		r.nodes[n.next].prev = n.prev
	} else {
		r.tail = n.prev
	}
}

func (r *recentKeys) pushFront(i int32) {
	r.nodes[i].prev, r.nodes[i].next = -1, r.head
	if r.head >= 0 {
		r.nodes[r.head].prev = i
	}
	r.head = i
	if r.tail < 0 {
		r.tail = i
	}
}
