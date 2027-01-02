// 来源：yetone/magpie internal/gateway/weighted.go@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"strconv"
	"sync"
)

type rounds struct {
	mu sync.Mutex
	m  map[string]*wrrRound
}

type wrrRound struct {
	cur        map[string]int
	acctCursor map[string]int
	total      int
}

func weightOf(c Candidate) int { return max(int(c.Weight), 1) }

func memberKey(c Candidate) string {
	return strconv.Itoa(c.stableMemberIndex()) + "|" + c.ProviderID + "|" + c.BackendModel
}

func appendMemberKey(dst []byte, c Candidate) []byte {
	dst = strconv.AppendInt(dst, int64(c.stableMemberIndex()), 10)
	dst = append(dst, '|')
	dst = append(dst, c.ProviderID...)
	dst = append(dst, '|')
	return append(dst, c.BackendModel...)
}

func (s *State) weightedFirst(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var restBuf [64]bool
	isRest, restCount, _ := s.restingMask(cs, s.now(), restBuf[:])
	type memberBucket struct {
		key        string
		weight     int
		awakeCount int
		firstAwake int
	}
	var buckets []memberBucket
	byKey := make(map[string]int, min(len(cs), 64))
	var bucketBuf [64]int
	var bucketOf []int
	if len(cs) <= len(bucketBuf) {
		bucketOf = bucketBuf[:len(cs)]
	} else {
		bucketOf = make([]int, len(cs))
	}
	var keyBuf [192]byte
	for i := range cs {
		mk := appendMemberKey(keyBuf[:0], cs[i])
		bIdx, ok := byKey[string(mk)]
		if !ok {
			k := string(mk)
			bIdx = len(buckets)
			buckets = append(buckets, memberBucket{key: k, weight: weightOf(cs[i]), firstAwake: -1})
			byKey[k] = bIdx
		}
		bucketOf[i] = bIdx
		if restCount == 0 || !isRest[i] {
			if buckets[bIdx].awakeCount == 0 {
				buckets[bIdx].firstAwake = i
			}
			buckets[bIdx].awakeCount++
		}
	}

	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	if s.rounds.m == nil {
		s.rounds.m = map[string]*wrrRound{}
	}
	if _, ok := s.rounds.m[group]; !ok && len(s.rounds.m) >= maxPoolEntries {
		evictOne(s.rounds.m)
	}
	r := s.rounds.m[group]
	if r == nil {
		r = &wrrRound{cur: map[string]int{}, acctCursor: map[string]int{}}
		s.rounds.m[group] = r
	}
	for k := range r.cur {
		if _, ok := byKey[k]; !ok {
			delete(r.cur, k)
			delete(r.acctCursor, k)
		}
	}

	bestBucketIdx := -1
	total := 0
	for i := range buckets {
		if buckets[i].awakeCount == 0 {
			continue
		}
		r.cur[buckets[i].key] += buckets[i].weight
		total += buckets[i].weight
		if bestBucketIdx < 0 || r.cur[buckets[i].key] > r.cur[buckets[bestBucketIdx].key] {
			bestBucketIdx = i
		}
	}
	if bestBucketIdx < 0 {
		return cs
	}
	bestBucket := &buckets[bestBucketIdx]
	r.cur[bestBucket.key] -= total
	r.total = total

	acctIdx := r.acctCursor[bestBucket.key] % bestBucket.awakeCount
	r.acctCursor[bestBucket.key] = acctIdx + 1
	best := bestBucket.firstAwake
	if acctIdx > 0 {
		seen := 0
		for i := bestBucket.firstAwake; i < len(cs); i++ {
			if bucketOf[i] == bestBucketIdx && (restCount == 0 || !isRest[i]) {
				if seen == acctIdx {
					best = i
					break
				}
				seen++
			}
		}
	}
	if best == 0 {
		return cs
	}
	picked := cs[best]
	copy(cs[1:best+1], cs[:best])
	cs[0] = picked
	return cs
}

const weightSlack = 20

func (s *State) weightedAhead(group string, picked, kept Candidate) bool {
	pk, kk := memberKey(picked), memberKey(kept)
	if pk == kk {
		return false
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	r := s.rounds.m[group]
	if r == nil || r.total <= 0 {
		return false
	}
	curP, okP := r.cur[pk]
	curK, okK := r.cur[kk]
	if !okP || !okK {
		return false
	}
	return (curP-curK)/r.total > weightSlack
}

func (s *State) weightedKept(group string, picked, kept Candidate) {
	pk, kk := memberKey(picked), memberKey(kept)
	if pk == kk {
		return
	}
	s.rounds.mu.Lock()
	defer s.rounds.mu.Unlock()
	r := s.rounds.m[group]
	if r == nil {
		return
	}
	if _, ok := r.cur[kk]; !ok {
		return
	}
	if _, ok := r.cur[pk]; !ok {
		return
	}
	r.cur[pk] += r.total
	r.cur[kk] -= r.total
}
