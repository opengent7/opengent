// 来源：yetone/magpie internal/gateway/sink.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

type sinkNode struct {
	who  string
	prev *sinkNode
	next *sinkNode
}

type sinking struct {
	at   time.Time
	n    uint64
	node *sinkNode
}

const maxSunkEntries = 4096

type sinks struct {
	mu         sync.RWMutex
	m          map[string]sinking
	n          uint64
	head       *sinkNode
	tail       *sinkNode
	listLen    int
	maxEntries int
}

func (k *sinks) cap() int {
	if k.maxEntries > 0 {
		return k.maxEntries
	}
	return maxSunkEntries
}

func (k *sinks) linkTailLocked(node *sinkNode) {
	node.prev = k.tail
	node.next = nil
	if k.tail != nil {
		k.tail.next = node
	} else {
		k.head = node
	}
	k.tail = node
	k.listLen++
}

func (k *sinks) unlinkLocked(node *sinkNode) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		k.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		k.tail = node.prev
	}
	node.prev = nil
	node.next = nil
	k.listLen--
}

func (k *sinks) moveToTailLocked(node *sinkNode) {
	if node == k.tail {
		return
	}
	k.unlinkLocked(node)
	k.linkTailLocked(node)
}

func (k *sinks) maybeCompactLocked() {
	if len(k.m) == 0 {
		if k.head != nil {
			k.head = nil
			k.tail = nil
			k.listLen = 0
		}
		return
	}
	zombies := k.listLen - len(k.m)
	if zombies <= 0 || zombies < max(len(k.m), 64) {
		return
	}
	for node := k.head; node != nil; {
		next := node.next
		if cur, ok := k.m[node.who]; !ok || cur.node != node {
			k.unlinkLocked(node)
		}
		node = next
	}
}

func (k *sinks) sink(who string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]sinking{}
	}
	k.maybeCompactLocked()
	if entry, exists := k.m[who]; exists {
		node := entry.node
		if node == nil {
			node = &sinkNode{who: who}
			k.linkTailLocked(node)
		} else {
			k.moveToTailLocked(node)
		}
		k.n++
		k.m[who] = sinking{at: now, n: k.n, node: node}
		return
	}
	limit := k.cap()
	var reused *sinkNode
	for len(k.m) >= limit && k.head != nil {
		oldest := k.head
		k.unlinkLocked(oldest)
		if cur, ok := k.m[oldest.who]; ok && cur.node == oldest {
			delete(k.m, oldest.who)
		}
		reused = oldest
	}
	for len(k.m) >= limit {
		var oldestKey string
		var oldestSeq uint64
		first := true
		for key, entry := range k.m {
			if first || entry.n < oldestSeq {
				oldestKey, oldestSeq, first = key, entry.n, false
			}
		}
		if first {
			break
		}
		if entry := k.m[oldestKey]; entry.node != nil {
			k.unlinkLocked(entry.node)
		}
		delete(k.m, oldestKey)
	}
	node := reused
	if node == nil {
		node = &sinkNode{who: who}
	} else {
		node.who = who
	}
	k.linkTailLocked(node)
	k.n++
	k.m[who] = sinking{at: now, n: k.n, node: node}
}

type sunkCand struct {
	cand Candidate
	seq  uint64
}

func (s *State) sinkLastInPlace(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	s.sunk.mu.RLock()
	if len(s.sunk.m) == 0 {
		s.sunk.mu.RUnlock()
		return cs
	}
	var seqBuf [64]uint64
	var seqs []uint64
	if len(cs) <= len(seqBuf) {
		seqs = seqBuf[:len(cs)]
	} else {
		seqs = make([]uint64, len(cs))
	}
	var keyBuf [128]byte
	sunkCount := 0
	firstSunk := -1
	alreadyOrdered := true
	var prevSeq uint64
	for i := range cs {
		k := append(keyBuf[:0], cs[i].ProviderID...)
		k = append(k, '/')
		k = append(k, cs[i].AccountID...)
		if n := s.sunk.m[string(k)].n; n > 0 {
			seqs[i] = n
			sunkCount++
			if firstSunk < 0 {
				firstSunk = i
			}
			if n < prevSeq {
				alreadyOrdered = false
			}
			prevSeq = n
		}
	}
	s.sunk.mu.RUnlock()
	if sunkCount == 0 || (firstSunk == len(cs)-sunkCount && alreadyOrdered) {
		return cs
	}
	sunk := make([]sunkCand, 0, sunkCount)
	w := firstSunk
	for i := firstSunk; i < len(cs); i++ {
		if seqs[i] == 0 {
			cs[w] = cs[i]
			w++
		} else {
			sunk = append(sunk, sunkCand{cand: cs[i], seq: seqs[i]})
		}
	}
	if len(sunk) > 1 && !alreadyOrdered {
		slices.SortStableFunc(sunk, func(a, b sunkCand) int {
			return cmp.Compare(a.seq, b.seq)
		})
	}
	for i := range sunk {
		cs[w+i] = sunk[i].cand
	}
	return cs
}

func (s *State) sinkLast(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	s.sunk.mu.RLock()
	if len(s.sunk.m) == 0 {
		s.sunk.mu.RUnlock()
		return cs
	}
	var seqBuf [64]uint64
	var seqs []uint64
	if len(cs) <= len(seqBuf) {
		seqs = seqBuf[:len(cs)]
	} else {
		seqs = make([]uint64, len(cs))
	}
	var keyBuf [128]byte
	sunkCount := 0
	for i := range cs {
		k := append(keyBuf[:0], cs[i].ProviderID...)
		k = append(k, '/')
		k = append(k, cs[i].AccountID...)
		if n := s.sunk.m[string(k)].n; n > 0 {
			seqs[i] = n
			sunkCount++
		}
	}
	s.sunk.mu.RUnlock()
	if sunkCount == 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	sunk := make([]sunkCand, 0, sunkCount)
	for i := range cs {
		if seqs[i] == 0 {
			out = append(out, cs[i])
		} else {
			sunk = append(sunk, sunkCand{cand: cs[i], seq: seqs[i]})
		}
	}
	if len(sunk) > 1 {
		slices.SortStableFunc(sunk, func(a, b sunkCand) int {
			return cmp.Compare(a.seq, b.seq)
		})
	}
	for i := range sunk {
		out = append(out, sunk[i].cand)
	}
	return out
}
