package pii

import (
	"bytes"
	"math"
	"sort"
	"strings"
)

type acPattern struct {
	bytes   []byte
	termIdx int32
}

type acNode struct {
	fail      int32
	dictLink  int32
	termIdx   int32
	firstNext int32
	edgeLen   uint16
	firstCh   byte
	_         byte
}

type acMatch struct {
	start   int
	end     int
	termIdx int
}

type acMatcher struct {
	singlePat        []byte
	singleStr        string
	singleTermIdx    int32
	minLen           int
	uniqueStartCount int
	singleStartByte  byte
	usePrefix2       bool
	rootNext         [256]int32
	rootEdge         [256]uint8
	prefix2          [8192]uint8
	nodes            []acNode
	edgeBytes        []byte
	edgeNexts        []int32
	termLens         []int
	approxBytes      int
}

type acBuildNode struct {
	firstChild  int32
	lastChild   int32
	nextSibling int32
	termIdx     int32
	childCount  uint16
	edgeByte    byte
}

func buildACMatcher(pats []acPattern, maxTermIdx int) *acMatcher {
	if len(pats) == 0 {
		return nil
	}
	if len(pats) == 1 {
		p := pats[0]
		cp := make([]byte, len(p.bytes))
		copy(cp, p.bytes)
		return &acMatcher{
			singlePat:     cp,
			singleStr:     string(cp),
			singleTermIdx: p.termIdx,
			minLen:        len(cp),
			approxBytes:   len(cp)*2 + 128,
		}
	}

	sorted := make([]acPattern, len(pats))
	copy(sorted, pats)
	sort.Slice(sorted, func(i, j int) bool {
		c := bytes.Compare(sorted[i].bytes, sorted[j].bytes)
		if c != 0 {
			return c < 0
		}
		return sorted[i].termIdx < sorted[j].termIdx
	})

	totalBytes := 1
	minLen := len(sorted[0].bytes)
	for i := range sorted {
		l := len(sorted[i].bytes)
		if l > math.MaxInt32-totalBytes {
			return nil
		}
		totalBytes += l
		if l < minLen {
			minLen = l
		}
	}

	buildNodes := make([]acBuildNode, 1, min(totalBytes+1, 4096))
	buildNodes[0].termIdx = -1

	termLens := make([]int, maxTermIdx)
	for i := range sorted {
		p := sorted[i].bytes
		tIdx := sorted[i].termIdx
		if int(tIdx) < len(termLens) {
			termLens[tIdx] = len(p)
		}
		u := int32(0)
		for j := range len(p) {
			ch := p[j]
			last := buildNodes[u].lastChild
			if last != 0 && buildNodes[last].edgeByte == ch {
				u = last
				continue
			}
			nextIdx := int32(len(buildNodes)) //nolint:gosec // bounded by totalBytes <= math.MaxInt32
			buildNodes = append(buildNodes, acBuildNode{
				termIdx:  -1,
				edgeByte: ch,
			})
			if buildNodes[u].firstChild == 0 {
				buildNodes[u].firstChild = nextIdx
			} else {
				buildNodes[last].nextSibling = nextIdx
			}
			buildNodes[u].lastChild = nextIdx
			buildNodes[u].childCount++
			u = nextIdx
		}
		if buildNodes[u].termIdx < 0 || tIdx < buildNodes[u].termIdx {
			buildNodes[u].termIdx = tIdx
		}
	}

	multiEdges := 0
	for i := 1; i < len(buildNodes); i++ {
		if buildNodes[i].childCount >= 2 {
			multiEdges += int(buildNodes[i].childCount)
		}
	}

	ac := &acMatcher{
		minLen:     minLen,
		usePrefix2: minLen >= 2,
		nodes:      make([]acNode, len(buildNodes)),
		edgeBytes:  make([]byte, 0, multiEdges),
		edgeNexts:  make([]int32, 0, multiEdges),
		termLens:   termLens,
	}

	ac.nodes[0] = acNode{
		fail:     0,
		dictLink: -1,
		termIdx:  -1,
	}
	for ch := buildNodes[0].firstChild; ch != 0; ch = buildNodes[ch].nextSibling {
		b := buildNodes[ch].edgeByte
		ac.rootNext[b] = ch
		ac.rootEdge[b] = 1
		ac.uniqueStartCount++
		ac.singleStartByte = b
	}

	if ac.usePrefix2 {
		for i := range sorted {
			p := sorted[i].bytes
			pair := uint16(p[0])<<8 | uint16(p[1])
			ac.prefix2[pair>>3] |= 1 << (pair & 7)
		}
	}

	for i := 1; i < len(buildNodes); i++ {
		bn := &buildNodes[i]
		n := &ac.nodes[i]
		n.dictLink = -1
		n.termIdx = bn.termIdx
		n.edgeLen = bn.childCount
		switch bn.childCount {
		case 0:
		case 1:
			child := bn.firstChild
			n.firstCh = buildNodes[child].edgeByte
			n.firstNext = child
		default:
			n.firstNext = int32(len(ac.edgeBytes)) //nolint:gosec // bounded by totalBytes <= math.MaxInt32
			for child := bn.firstChild; child != 0; child = buildNodes[child].nextSibling {
				ac.edgeBytes = append(ac.edgeBytes, buildNodes[child].edgeByte)
				ac.edgeNexts = append(ac.edgeNexts, child)
			}
		}
	}

	queue := make([]int32, 0, len(buildNodes))
	for child := buildNodes[0].firstChild; child != 0; child = buildNodes[child].nextSibling {
		ac.nodes[child].fail = 0
		ac.nodes[child].dictLink = -1
		queue = append(queue, child)
	}
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		un := &ac.nodes[u]
		uFail := un.fail
		switch un.edgeLen {
		case 0:
		case 1:
			ac.linkChild(uFail, un.firstCh, un.firstNext)
			queue = append(queue, un.firstNext)
		default:
			off := un.firstNext
			end := off + int32(un.edgeLen)
			for idx := off; idx < end; idx++ {
				v := ac.edgeNexts[idx]
				ac.linkChild(uFail, ac.edgeBytes[idx], v)
				queue = append(queue, v)
			}
		}
	}

	ac.approxBytes = len(ac.nodes)*20 + len(ac.edgeBytes) + len(ac.edgeNexts)*4 + len(ac.termLens)*4 + 9472
	return ac
}

func (ac *acMatcher) linkChild(uFail int32, ch byte, v int32) {
	f := uFail
	for f != 0 {
		if nxt := ac.gotoNonRoot(f, ch); nxt != 0 {
			ac.nodes[v].fail = nxt
			if ac.nodes[nxt].termIdx >= 0 {
				ac.nodes[v].dictLink = nxt
			} else {
				ac.nodes[v].dictLink = ac.nodes[nxt].dictLink
			}
			return
		}
		f = ac.nodes[f].fail
	}
	nxt := ac.rootNext[ch]
	ac.nodes[v].fail = nxt
	if nxt != 0 {
		if ac.nodes[nxt].termIdx >= 0 {
			ac.nodes[v].dictLink = nxt
		} else {
			ac.nodes[v].dictLink = ac.nodes[nxt].dictLink
		}
	} else {
		ac.nodes[v].dictLink = -1
	}
}

func (ac *acMatcher) gotoNonRoot(state int32, ch byte) int32 {
	n := &ac.nodes[state]
	switch n.edgeLen {
	case 0:
		return 0
	case 1:
		if n.firstCh == ch {
			return n.firstNext
		}
		return 0
	default:
		off := n.firstNext
		cnt := int32(n.edgeLen)
		if cnt <= 8 {
			end := off + cnt
			for idx := off; idx < end; idx++ {
				if ac.edgeBytes[idx] == ch {
					return ac.edgeNexts[idx]
				}
			}
			return 0
		}
		lo, hi := off, off+cnt-1
		for lo <= hi {
			mid := lo + (hi-lo)/2
			mc := ac.edgeBytes[mid]
			if mc == ch {
				return ac.edgeNexts[mid]
			}
			if mc < ch {
				lo = mid + 1
			} else {
				hi = mid - 1
			}
		}
		return 0
	}
}

func (ac *acMatcher) step(state int32, ch byte) int32 {
	for state != 0 {
		if nxt := ac.gotoNonRoot(state, ch); nxt != 0 {
			return nxt
		}
		state = ac.nodes[state].fail
	}
	return ac.rootNext[ch]
}

func (ac *acMatcher) skipFromRootBytes(b []byte, i int) int {
	n := len(b)
	if ac.uniqueStartCount == 1 {
		sb := ac.singleStartByte
		for i < n {
			rel := bytes.IndexByte(b[i:], sb)
			if rel < 0 {
				return n
			}
			i += rel
			if !ac.usePrefix2 {
				return i
			}
			if i+1 >= n {
				return n
			}
			pair := uint16(b[i])<<8 | uint16(b[i+1])
			if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
				return i
			}
			i++
		}
		return n
	}

	if ac.usePrefix2 {
		limit := n - 1
		if ac.uniqueStartCount <= 32 {
			for i < limit {
				for i+8 <= limit &&
					ac.rootEdge[b[i]]|ac.rootEdge[b[i+1]]|ac.rootEdge[b[i+2]]|ac.rootEdge[b[i+3]]|
						ac.rootEdge[b[i+4]]|ac.rootEdge[b[i+5]]|ac.rootEdge[b[i+6]]|ac.rootEdge[b[i+7]] == 0 {
					i += 8
				}
				for i < limit && ac.rootEdge[b[i]] == 0 {
					i++
				}
				if i >= limit {
					return n
				}
				pair := uint16(b[i])<<8 | uint16(b[i+1])
				if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
					return i
				}
				i++
			}
			return n
		}
		_ = b[limit]
		prev := uint16(b[i])
		for i < limit {
			next := uint16(b[i+1])
			pair := prev<<8 | next
			if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
				return i
			}
			prev = next
			i++
		}
		return n
	}

	for i+8 <= n &&
		ac.rootEdge[b[i]]|ac.rootEdge[b[i+1]]|ac.rootEdge[b[i+2]]|ac.rootEdge[b[i+3]]|
			ac.rootEdge[b[i+4]]|ac.rootEdge[b[i+5]]|ac.rootEdge[b[i+6]]|ac.rootEdge[b[i+7]] == 0 {
		i += 8
	}
	for i < n && ac.rootEdge[b[i]] == 0 {
		i++
	}
	return i
}

func (ac *acMatcher) skipFromRootString(s string, i int) int {
	n := len(s)
	if ac.uniqueStartCount == 1 {
		sb := ac.singleStartByte
		for i < n {
			rel := strings.IndexByte(s[i:], sb)
			if rel < 0 {
				return n
			}
			i += rel
			if !ac.usePrefix2 {
				return i
			}
			if i+1 >= n {
				return n
			}
			pair := uint16(s[i])<<8 | uint16(s[i+1])
			if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
				return i
			}
			i++
		}
		return n
	}

	if ac.usePrefix2 {
		limit := n - 1
		if ac.uniqueStartCount <= 32 {
			for i < limit {
				for i+8 <= limit &&
					ac.rootEdge[s[i]]|ac.rootEdge[s[i+1]]|ac.rootEdge[s[i+2]]|ac.rootEdge[s[i+3]]|
						ac.rootEdge[s[i+4]]|ac.rootEdge[s[i+5]]|ac.rootEdge[s[i+6]]|ac.rootEdge[s[i+7]] == 0 {
					i += 8
				}
				for i < limit && ac.rootEdge[s[i]] == 0 {
					i++
				}
				if i >= limit {
					return n
				}
				pair := uint16(s[i])<<8 | uint16(s[i+1])
				if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
					return i
				}
				i++
			}
			return n
		}
		_ = s[limit]
		prev := uint16(s[i])
		for i < limit {
			next := uint16(s[i+1])
			pair := prev<<8 | next
			if ac.prefix2[pair>>3]&(1<<(pair&7)) != 0 {
				return i
			}
			prev = next
			i++
		}
		return n
	}

	for i+8 <= n &&
		ac.rootEdge[s[i]]|ac.rootEdge[s[i+1]]|ac.rootEdge[s[i+2]]|ac.rootEdge[s[i+3]]|
			ac.rootEdge[s[i+4]]|ac.rootEdge[s[i+5]]|ac.rootEdge[s[i+6]]|ac.rootEdge[s[i+7]] == 0 {
		i += 8
	}
	for i < n && ac.rootEdge[s[i]] == 0 {
		i++
	}
	return i
}

func (ac *acMatcher) containsBytes(b []byte) bool {
	if ac == nil || len(b) < ac.minLen {
		return false
	}
	if ac.singlePat != nil {
		return bytes.Contains(b, ac.singlePat)
	}
	n := len(b)
	state := int32(0)
	for i := 0; i < n; {
		if state == 0 {
			i = ac.skipFromRootBytes(b, i)
			if i >= n {
				return false
			}
			state = ac.rootNext[b[i]]
			if ac.nodes[state].termIdx >= 0 || ac.nodes[state].dictLink >= 0 {
				return true
			}
			i++
			continue
		}
		state = ac.step(state, b[i])
		if state != 0 && (ac.nodes[state].termIdx >= 0 || ac.nodes[state].dictLink >= 0) {
			return true
		}
		i++
	}
	return false
}

func (ac *acMatcher) findMatches(s string, maxMatches int, fixed *[16]acMatch) (fixedLen int, extra []acMatch, overflow bool) {
	if ac == nil || len(s) < ac.minLen {
		return 0, nil, false
	}
	push := func(m acMatch) bool {
		total := fixedLen + len(extra)
		if total >= maxMatches {
			return false
		}
		if fixedLen < len(fixed) {
			fixed[fixedLen] = m
			fixedLen++
			return true
		}
		extra = append(extra, m)
		return true
	}

	if ac.singlePat != nil {
		pat := ac.singleStr
		tIdx := int(ac.singleTermIdx)
		pLen := len(pat)
		for pos := 0; pos+pLen <= len(s); {
			rel := strings.Index(s[pos:], pat)
			if rel < 0 {
				break
			}
			start := pos + rel
			if !push(acMatch{start: start, end: start + pLen, termIdx: tIdx}) {
				return fixedLen, extra, true
			}
			pos = start + 1
		}
		return fixedLen, extra, false
	}

	n := len(s)
	state := int32(0)
	for i := 0; i < n; {
		if state == 0 {
			i = ac.skipFromRootString(s, i)
			if i >= n {
				break
			}
			state = ac.rootNext[s[i]]
		} else {
			state = ac.step(state, s[i])
		}
		if state != 0 {
			nd := &ac.nodes[state]
			end := i + 1
			if nd.termIdx >= 0 {
				if !push(acMatch{
					start:   end - ac.termLens[nd.termIdx],
					end:     end,
					termIdx: int(nd.termIdx),
				}) {
					return fixedLen, extra, true
				}
			}
			for d := nd.dictLink; d >= 0; d = ac.nodes[d].dictLink {
				tIdx := ac.nodes[d].termIdx
				if !push(acMatch{
					start:   end - ac.termLens[tIdx],
					end:     end,
					termIdx: int(tIdx),
				}) {
					return fixedLen, extra, true
				}
			}
		}
		i++
	}
	return fixedLen, extra, false
}

func (ac *acMatcher) collectHitTerms(s string, hitBits []uint64) {
	if ac == nil || len(s) < ac.minLen {
		return
	}
	if ac.singlePat != nil {
		if ac.singleTermIdx >= 0 && strings.Contains(s, ac.singleStr) {
			t := uint(ac.singleTermIdx)
			hitBits[t>>6] |= 1 << (t & 63)
		}
		return
	}
	n := len(s)
	state := int32(0)
	for i := 0; i < n; {
		if state == 0 {
			i = ac.skipFromRootString(s, i)
			if i >= n {
				break
			}
			state = ac.rootNext[s[i]]
		} else {
			state = ac.step(state, s[i])
		}
		if state != 0 {
			nd := &ac.nodes[state]
			if nd.termIdx >= 0 {
				t := uint(nd.termIdx)
				hitBits[t>>6] |= 1 << (t & 63)
			}
			for d := nd.dictLink; d >= 0; d = ac.nodes[d].dictLink {
				tIdx := ac.nodes[d].termIdx
				if tIdx < 0 {
					continue
				}
				t := uint(tIdx)
				if hitBits[t>>6]&(1<<(t&63)) != 0 {
					break
				}
				hitBits[t>>6] |= 1 << (t & 63)
			}
		}
		i++
	}
}
