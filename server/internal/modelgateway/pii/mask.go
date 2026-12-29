package pii

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	placeholderPrefix = "__OG_PII_"
	placeholderSuffix = "__"
	maxPlaceholderLen = 48
)

var rePlaceholder = regexp.MustCompile(`__OG_PII_(?:EMAIL|SECRET|CN_ID|SSN|CARD|CN_PHONE|IP|CUSTOM)_[0-9a-f]{12}__`)

func containsIssuedPlaceholder(m string, sess *Session) bool {
	if !strings.Contains(m, placeholderPrefix) {
		return false
	}
	for _, tok := range rePlaceholder.FindAllString(m, -1) {
		if _, ok := sess.lookup(tok); ok {
			return true
		}
	}
	return false
}

const (
	charWord uint8 = 1 << iota
	charDigit
	charEmailLocal
	charEmailDom
	charAlpha
	charUpperAlnum
	charAlnum
	charSecretTok
)

var asciiClass = func() [256]uint8 {
	var t [256]uint8
	for c := '0'; c <= '9'; c++ {
		t[c] |= charWord | charDigit | charEmailLocal | charEmailDom | charUpperAlnum | charAlnum | charSecretTok
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[c] |= charWord | charEmailLocal | charEmailDom | charAlpha | charUpperAlnum | charAlnum | charSecretTok
	}
	for c := 'a'; c <= 'z'; c++ {
		t[c] |= charWord | charEmailLocal | charEmailDom | charAlpha | charAlnum | charSecretTok
	}
	t['_'] |= charWord | charEmailLocal | charSecretTok
	t['.'] |= charEmailLocal | charEmailDom
	t['-'] |= charEmailLocal | charEmailDom | charSecretTok
	t['%'] |= charEmailLocal
	t['+'] |= charEmailLocal
	return t
}()

func isWordByte(c byte) bool {
	return asciiClass[c]&charWord != 0
}

func isWordBoundary(s string, pos int) bool {
	left := pos > 0 && asciiClass[s[pos-1]]&charWord != 0
	right := pos < len(s) && asciiClass[s[pos]]&charWord != 0
	return left != right
}

type piiHintMask uint16

const (
	hintEmail piiHintMask = 1 << iota
	hintSecretSK
	hintSecretAKIA
	hintSecretGHP
	hintSecretGLPAT
	hintCNID
	hintSSN
	hintCard
	hintPhone
	hintIP
	hintSecret = hintSecretSK | hintSecretAKIA | hintSecretGHP | hintSecretGLPAT
)

type piiSpan struct {
	lo int
	hi int
}

func (sp *piiSpan) add(lo, hi int) {
	if sp.hi < 0 {
		sp.lo = lo
		sp.hi = hi
		return
	}
	if lo < sp.lo {
		sp.lo = lo
	}
	if hi > sp.hi {
		sp.hi = hi
	}
}

type piiScanBounds struct {
	email  piiSpan
	secret piiSpan
	cnid   piiSpan
	ssn    piiSpan
	card   piiSpan
	phone  piiSpan
	ip     piiSpan
}

func newScanBounds() piiScanBounds {
	return piiScanBounds{
		email:  piiSpan{hi: -1},
		secret: piiSpan{hi: -1},
		cnid:   piiSpan{hi: -1},
		ssn:    piiSpan{hi: -1},
		card:   piiSpan{hi: -1},
		phone:  piiSpan{hi: -1},
		ip:     piiSpan{hi: -1},
	}
}

var piiTextTrigger = func() [256]uint8 {
	var t [256]uint8
	for c := '0'; c <= '9'; c++ {
		t[c] = 1
	}
	t['-'] = 2
	t['@'] = 3
	t['_'] = 4
	t['A'] = 5
	return t
}()

var piiRawJSONTrigger = func() [256]uint8 {
	t := piiTextTrigger
	t['\\'] = 6
	return t
}()

func scanTextPIICandidates(s string) (piiHintMask, piiScanBounds) {
	var hints piiHintMask
	bounds := newScanBounds()
	consecDigits := 0
	dashDigits := 0
	dashCount := 0
	lastWasDash := false
	spaceDigits := 0
	lastWasSpace := false
	dotGroups := 0
	dotGroupDigits := 0

	n := len(s)
	for i := 0; i < n; {
		if dashDigits == 0 && spaceDigits == 0 && dotGroupDigits == 0 && dotGroups == 0 {
			for i+8 <= n &&
				piiTextTrigger[s[i]]|piiTextTrigger[s[i+1]]|piiTextTrigger[s[i+2]]|piiTextTrigger[s[i+3]]|
					piiTextTrigger[s[i+4]]|piiTextTrigger[s[i+5]]|piiTextTrigger[s[i+6]]|piiTextTrigger[s[i+7]] == 0 {
				i += 8
			}
			for i+4 <= n && piiTextTrigger[s[i]]|piiTextTrigger[s[i+1]]|piiTextTrigger[s[i+2]]|piiTextTrigger[s[i+3]] == 0 {
				i += 4
			}
			if i >= n {
				break
			}
		}
		c := s[i]
		if c >= '0' && c <= '9' {
			consecDigits++
			dashDigits++
			lastWasDash = false
			spaceDigits++
			lastWasSpace = false
			dotGroupDigits++
			if consecDigits >= 11 {
				hints |= hintPhone
				bounds.phone.add(max(0, i-10), i)
				if consecDigits >= 17 {
					hints |= hintCNID
					bounds.cnid.add(max(0, i-16), i)
				}
			}
			if dashDigits >= 9 && dashCount >= 2 {
				hints |= hintSSN
				bounds.ssn.add(max(0, i-10), i)
			}
			if dashDigits >= 13 || spaceDigits >= 13 {
				hints |= hintCard
				bounds.card.add(max(0, i-24), i)
			}
			if dotGroups >= 3 && dotGroupDigits >= 1 && dotGroupDigits <= 3 {
				hints |= hintIP
				bounds.ip.add(max(0, i-14), i)
			}
			i++
			continue
		}
		consecDigits = 0
		switch c {
		case '.':
			if dotGroupDigits >= 1 && dotGroupDigits <= 3 {
				dotGroups++
				dotGroupDigits = 0
			} else {
				dotGroups = 0
				dotGroupDigits = 0
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '-':
			dotGroups, dotGroupDigits = 0, 0
			if dashDigits > 0 && !lastWasDash {
				lastWasDash = true
				dashCount++
			} else {
				dashDigits = 0
				dashCount = 0
				lastWasDash = false
			}
			spaceDigits = 0
			lastWasSpace = false
			if i >= 2 && s[i-1] == 'k' && s[i-2] == 's' {
				hints |= hintSecretSK
				bounds.secret.add(i-2, i-2)
			} else if i >= 5 && s[i-1] == 't' && s[i-2] == 'a' && s[i-3] == 'p' && s[i-4] == 'l' && s[i-5] == 'g' {
				hints |= hintSecretGLPAT
				bounds.secret.add(i-5, i-5)
			}
		case ' ':
			dotGroups, dotGroupDigits = 0, 0
			if spaceDigits > 0 && !lastWasSpace {
				lastWasSpace = true
			} else {
				spaceDigits = 0
				lastWasSpace = false
			}
			dashDigits = 0
			dashCount = 0
			lastWasDash = false
		case '@':
			hints |= hintEmail
			bounds.email.add(i, i)
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '_':
			if i >= 3 && s[i-1] == 'p' && s[i-2] == 'h' && s[i-3] == 'g' {
				hints |= hintSecretGHP
				bounds.secret.add(i-3, i-3)
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case 'A':
			if i+3 < n && s[i+1] == 'K' && s[i+2] == 'I' && s[i+3] == 'A' {
				hints |= hintSecretAKIA
				bounds.secret.add(i, i)
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		default:
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		}
		i++
	}
	return hints, bounds
}

func scanRawBodyPIICandidates(b []byte) bool {
	return scanRawBodyWithFlags(b, defaultRawScanConfig)
}

var defaultRawScanConfig = DefaultConfig()

func scanRawBodyWithFlags(b []byte, cfg Config) bool {
	consecDigits := 0
	dashDigits := 0
	dashCount := 0
	lastWasDash := false
	spaceDigits := 0
	lastWasSpace := false
	dotGroups := 0
	dotGroupDigits := 0

	checkEmails := cfg.Emails
	checkPhones := cfg.Phones
	checkIPs := cfg.IPs
	checkSecrets := cfg.Secrets
	checkCards := cfg.CreditCards
	checkNatIDs := cfg.NationalIDs

	n := len(b)
	for i := 0; i < n; {
		if dashDigits == 0 && spaceDigits == 0 && dotGroupDigits == 0 && dotGroups == 0 {
			for i+8 <= n &&
				piiRawJSONTrigger[b[i]]|piiRawJSONTrigger[b[i+1]]|piiRawJSONTrigger[b[i+2]]|piiRawJSONTrigger[b[i+3]]|
					piiRawJSONTrigger[b[i+4]]|piiRawJSONTrigger[b[i+5]]|piiRawJSONTrigger[b[i+6]]|piiRawJSONTrigger[b[i+7]] == 0 {
				i += 8
			}
			for i+4 <= n && piiRawJSONTrigger[b[i]]|piiRawJSONTrigger[b[i+1]]|piiRawJSONTrigger[b[i+2]]|piiRawJSONTrigger[b[i+3]] == 0 {
				i += 4
			}
			if i >= n {
				break
			}
		}
		c := b[i]
		if c >= '0' && c <= '9' {
			consecDigits++
			dashDigits++
			lastWasDash = false
			spaceDigits++
			lastWasSpace = false
			dotGroupDigits++
			if (checkPhones && consecDigits >= 11) ||
				(checkNatIDs && consecDigits >= 17) ||
				(checkCards && (dashDigits >= 13 || spaceDigits >= 13)) ||
				(checkNatIDs && dashDigits >= 9 && dashCount >= 2) ||
				(checkIPs && dotGroups >= 3 && dotGroupDigits >= 1 && dotGroupDigits <= 3) {
				return true
			}
			i++
			continue
		}
		consecDigits = 0
		switch c {
		case '.':
			if dotGroupDigits >= 1 && dotGroupDigits <= 3 {
				dotGroups++
				dotGroupDigits = 0
			} else {
				dotGroups = 0
				dotGroupDigits = 0
			}
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '-':
			dotGroups, dotGroupDigits = 0, 0
			if dashDigits > 0 && !lastWasDash {
				lastWasDash = true
				dashCount++
			} else {
				dashDigits = 0
				dashCount = 0
				lastWasDash = false
			}
			spaceDigits = 0
			lastWasSpace = false
			if checkSecrets && ((i >= 2 && b[i-1] == 'k' && b[i-2] == 's') ||
				(i >= 5 && b[i-1] == 't' && b[i-2] == 'a' && b[i-3] == 'p' && b[i-4] == 'l' && b[i-5] == 'g')) {
				return true
			}
		case ' ':
			dotGroups, dotGroupDigits = 0, 0
			if spaceDigits > 0 && !lastWasSpace {
				lastWasSpace = true
			} else {
				spaceDigits = 0
				lastWasSpace = false
			}
			dashDigits = 0
			dashCount = 0
			lastWasDash = false
		case '@':
			if checkEmails {
				return true
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '\\':
			if i+1 < n && b[i+1] == 'u' {
				return true
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case '_':
			if checkSecrets && i >= 3 && b[i-1] == 'p' && b[i-2] == 'h' && b[i-3] == 'g' {
				return true
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		case 'A':
			if checkSecrets && i+3 < n && b[i+1] == 'K' && b[i+2] == 'I' && b[i+3] == 'A' {
				return true
			}
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		default:
			dotGroups, dotGroupDigits = 0, 0
			dashDigits, dashCount, lastWasDash = 0, 0, false
			spaceDigits, lastWasSpace = 0, false
		}
		i++
	}
	return false
}

func findEmailMatches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(s) {
		hi = len(s) - 1
	}
	if lo > hi {
		return
	}
	searchEnd := hi + 1
	minStart := 0
	for pos := lo; pos < searchEnd; {
		rel := strings.IndexByte(s[pos:searchEnd], '@')
		if rel < 0 {
			return
		}
		at := pos + rel
		l := at
		for l > minStart && asciiClass[s[l-1]]&charEmailLocal != 0 {
			l--
		}
		start := l
		for start < at && !isWordBoundary(s, start) {
			start++
		}
		if start == at {
			pos = at + 1
			continue
		}
		r := at + 1
		for r < len(s) && asciiClass[s[r]]&charEmailDom != 0 {
			r++
		}
		end := -1
		for dot := r - 2; dot >= at+2; dot-- {
			if s[dot] != '.' {
				continue
			}
			letters := 0
			for dot+1+letters < len(s) && letters < 25 && asciiClass[s[dot+1+letters]]&charAlpha != 0 {
				letters++
			}
			if letters >= 2 && letters <= 24 {
				candEnd := dot + 1 + letters
				if candEnd == len(s) || !isWordByte(s[candEnd]) {
					end = candEnd
					break
				}
			}
		}
		if end > 0 {
			emit(start, end)
			minStart = end
			pos = end
			continue
		}
		pos = at + 1
	}
}

func findSecretMatches(s string, hints piiHintMask, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(s) {
		hi = len(s) - 1
	}
	if lo > hi {
		return
	}
	const (
		prefSK    = "sk-"
		prefAKIA  = "AKIA"
		prefGHP   = "ghp_"
		prefGLPAT = "glpat-"
	)
	findNext := func(enabled bool, pref string, from int) int {
		if !enabled {
			return -1
		}
		end := min(len(s), hi+len(pref))
		if from >= end {
			return -1
		}
		rel := strings.Index(s[from:end], pref)
		if rel < 0 {
			return -1
		}
		return from + rel
	}
	enSK := hints&hintSecretSK != 0
	enAKIA := hints&hintSecretAKIA != 0
	enGHP := hints&hintSecretGHP != 0
	enGLPAT := hints&hintSecretGLPAT != 0
	nextSK := findNext(enSK, prefSK, lo)
	nextAKIA := findNext(enAKIA, prefAKIA, lo)
	nextGHP := findNext(enGHP, prefGHP, lo)
	nextGLPAT := findNext(enGLPAT, prefGLPAT, lo)
	for {
		bestK := -1
		bestIdx := len(s)
		if nextSK >= 0 && nextSK < bestIdx {
			bestIdx = nextSK
			bestK = 0
		}
		if nextAKIA >= 0 && nextAKIA < bestIdx {
			bestIdx = nextAKIA
			bestK = 1
		}
		if nextGHP >= 0 && nextGHP < bestIdx {
			bestIdx = nextGHP
			bestK = 2
		}
		if nextGLPAT >= 0 && nextGLPAT < bestIdx {
			bestIdx = nextGLPAT
			bestK = 3
		}
		if bestK < 0 {
			return
		}
		idx := bestIdx
		end := -1
		if idx == 0 || !isWordByte(s[idx-1]) {
			switch bestK {
			case 0, 3:
				prefLen := len(prefSK)
				if bestK == 3 {
					prefLen = len(prefGLPAT)
				}
				bodyStart := idx + prefLen
				r := bodyStart
				for r < len(s) && asciiClass[s[r]]&charSecretTok != 0 {
					r++
				}
				for r >= bodyStart+20 && !isWordBoundary(s, r) {
					r--
				}
				if r >= bodyStart+20 {
					end = r
				}
			case 1:
				if idx+20 <= len(s) && (idx+20 == len(s) || !isWordByte(s[idx+20])) {
					ok := true
					for j := idx + 4; j < idx+20; j++ {
						if asciiClass[s[j]]&charUpperAlnum == 0 {
							ok = false
							break
						}
					}
					if ok {
						end = idx + 20
					}
				}
			case 2:
				if idx+40 <= len(s) && (idx+40 == len(s) || !isWordByte(s[idx+40])) {
					ok := true
					for j := idx + 4; j < idx+40; j++ {
						if asciiClass[s[j]]&charAlnum == 0 {
							ok = false
							break
						}
					}
					if ok {
						end = idx + 40
					}
				}
			}
		}
		if end > 0 {
			emit(idx, end)
			if nextSK >= 0 && nextSK < end {
				nextSK = findNext(enSK, prefSK, end)
			}
			if nextAKIA >= 0 && nextAKIA < end {
				nextAKIA = findNext(enAKIA, prefAKIA, end)
			}
			if nextGHP >= 0 && nextGHP < end {
				nextGHP = findNext(enGHP, prefGHP, end)
			}
			if nextGLPAT >= 0 && nextGLPAT < end {
				nextGLPAT = findNext(enGLPAT, prefGLPAT, end)
			}
		} else {
			switch bestK {
			case 0:
				nextSK = findNext(enSK, prefSK, idx+1)
			case 1:
				nextAKIA = findNext(enAKIA, prefAKIA, idx+1)
			case 2:
				nextGHP = findNext(enGHP, prefGHP, idx+1)
			case 3:
				nextGLPAT = findNext(enGLPAT, prefGLPAT, idx+1)
			}
		}
	}
}

func findCNIDMatches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	endLimit := min(len(s), hi+2)
	searchStart := lo + 6
	if searchStart+12 > endLimit {
		return
	}
	searchEnd := endLimit - 10
	findCentury := func(pat string, from int) int {
		if from+2 > searchEnd {
			return -1
		}
		rel := strings.Index(s[from:searchEnd], pat)
		if rel < 0 {
			return -1
		}
		return from + rel
	}
	next19 := findCentury("19", searchStart)
	next20 := findCentury("20", searchStart)
	minStart := lo
	for {
		var idx int
		var is19 bool
		switch {
		case next19 >= 0 && (next20 < 0 || next19 < next20):
			idx = next19
			is19 = true
		case next20 >= 0:
			idx = next20
		default:
			return
		}
		start := idx - 6
		matched := false
		if start >= minStart && start+18 <= len(s) &&
			(start == 0 || !isWordByte(s[start-1])) &&
			(start+18 == len(s) || !isWordByte(s[start+18])) &&
			s[start] >= '1' && s[start] <= '9' {
			ok := true
			for j := start + 1; j < start+6; j++ {
				if asciiClass[s[j]]&charDigit == 0 {
					ok = false
					break
				}
			}
			if ok && asciiClass[s[start+8]]&charDigit != 0 && asciiClass[s[start+9]]&charDigit != 0 {
				m0, m1 := s[start+10], s[start+11]
				d0, d1 := s[start+12], s[start+13]
				monthOK := (m0 == '0' && m1 >= '1' && m1 <= '9') || (m0 == '1' && m1 >= '0' && m1 <= '2')
				dayOK := (d0 == '0' && d1 >= '1' && d1 <= '9') ||
					((d0 == '1' || d0 == '2') && d1 >= '0' && d1 <= '9') ||
					(d0 == '3' && (d1 == '0' || d1 == '1'))
				last := s[start+17]
				lastOK := (last >= '0' && last <= '9') || last == 'x' || last == 'X'
				if monthOK && dayOK && lastOK &&
					asciiClass[s[start+14]]&charDigit != 0 &&
					asciiClass[s[start+15]]&charDigit != 0 &&
					asciiClass[s[start+16]]&charDigit != 0 {
					matched = true
				}
			}
		}
		if matched {
			emit(start, start+18)
			minStart = start + 18
			nextFrom := minStart + 6
			if next19 >= 0 && next19 < nextFrom {
				next19 = findCentury("19", nextFrom)
			}
			if next20 >= 0 && next20 < nextFrom {
				next20 = findCentury("20", nextFrom)
			}
		} else if is19 {
			next19 = findCentury("19", idx+1)
		} else {
			next20 = findCentury("20", idx+1)
		}
	}
}

func findSSNMatches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	endLimit := min(len(s), hi+1)
	if lo+11 > endLimit {
		return
	}
	dashEnd := endLimit - 7
	minStart := lo
	for pos := lo + 3; pos < dashEnd; {
		rel := strings.IndexByte(s[pos:dashEnd], '-')
		if rel < 0 {
			return
		}
		d := pos + rel
		start := d - 3
		if start >= minStart && start+11 <= len(s) && s[start+6] == '-' &&
			(start == 0 || !isWordByte(s[start-1])) &&
			(start+11 == len(s) || !isWordByte(s[start+11])) &&
			asciiClass[s[start]]&charDigit != 0 &&
			asciiClass[s[start+1]]&charDigit != 0 &&
			asciiClass[s[start+2]]&charDigit != 0 &&
			asciiClass[s[start+4]]&charDigit != 0 &&
			asciiClass[s[start+5]]&charDigit != 0 &&
			asciiClass[s[start+7]]&charDigit != 0 &&
			asciiClass[s[start+8]]&charDigit != 0 &&
			asciiClass[s[start+9]]&charDigit != 0 &&
			asciiClass[s[start+10]]&charDigit != 0 {
			emit(start, start+11)
			minStart = start + 11
			pos = minStart + 3
			continue
		}
		pos = d + 1
	}
}

func findCNPhoneMatches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	endLimit := min(len(s), hi+1)
	if lo+11 > endLimit {
		return
	}
	startEnd := endLimit - 10
	for pos := lo; pos < startEnd; {
		rel := strings.IndexByte(s[pos:startEnd], '1')
		if rel < 0 {
			return
		}
		idx := pos + rel
		if s[idx+1] >= '3' && s[idx+1] <= '9' &&
			(idx == 0 || !isWordByte(s[idx-1])) &&
			(idx+11 == len(s) || !isWordByte(s[idx+11])) &&
			asciiClass[s[idx+2]]&charDigit != 0 &&
			asciiClass[s[idx+3]]&charDigit != 0 &&
			asciiClass[s[idx+4]]&charDigit != 0 &&
			asciiClass[s[idx+5]]&charDigit != 0 &&
			asciiClass[s[idx+6]]&charDigit != 0 &&
			asciiClass[s[idx+7]]&charDigit != 0 &&
			asciiClass[s[idx+8]]&charDigit != 0 &&
			asciiClass[s[idx+9]]&charDigit != 0 &&
			asciiClass[s[idx+10]]&charDigit != 0 {
			emit(idx, idx+11)
			pos = idx + 11
			continue
		}
		pos = idx + 1
	}
}

func matchCardAlt(s string, start int, sep byte) int {
	i := start
	digits := 1
	bestEnd := -1
	for digits < 19 {
		next := i + 1
		if next >= len(s) {
			break
		}
		if s[next] == sep {
			if next+1 < len(s) && asciiClass[s[next+1]]&charDigit != 0 {
				i = next + 1
				digits++
			} else {
				break
			}
		} else if asciiClass[s[next]]&charDigit != 0 {
			i = next
			digits++
		} else {
			break
		}
		if digits >= 13 && (i+1 == len(s) || !isWordByte(s[i+1])) {
			bestEnd = i + 1
		}
	}
	return bestEnd
}

func findCardMatches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	endLimit := min(len(s), hi+1)
	if lo+13 > endLimit {
		return
	}
	startEnd := endLimit - 12
	for pos := lo; pos < startEnd; {
		for pos < startEnd && asciiClass[s[pos]]&charDigit == 0 {
			pos++
		}
		if pos >= startEnd {
			return
		}
		if pos == 0 || !isWordByte(s[pos-1]) {
			end := matchCardAlt(s, pos, '-')
			if end < 0 {
				end = matchCardAlt(s, pos, ' ')
			}
			if end >= 0 {
				emit(pos, end)
				pos = end
				continue
			}
		}
		pos++
		for pos < startEnd && asciiClass[s[pos]]&charDigit != 0 {
			pos++
		}
	}
}

func findIPv4Matches(s string, lo, hi int, emit func(start, end int)) {
	if lo < 0 {
		lo = 0
	}
	endLimit := min(len(s), hi+1)
	if lo+7 > endLimit {
		return
	}
	startEnd := endLimit - 6
	for pos := lo; pos < startEnd; {
		for pos < startEnd && asciiClass[s[pos]]&charDigit == 0 {
			pos++
		}
		if pos >= startEnd {
			return
		}
		if pos == 0 || !isWordByte(s[pos-1]) {
			p := pos
			ok := true
			for oct := range 4 {
				d := 0
				for p < len(s) && d < 3 && asciiClass[s[p]]&charDigit != 0 {
					p++
					d++
				}
				if d == 0 {
					ok = false
					break
				}
				if oct < 3 {
					if p >= len(s) || s[p] != '.' {
						ok = false
						break
					}
					p++
				} else if p < len(s) && isWordByte(s[p]) {
					ok = false
					break
				}
			}
			if ok {
				emit(pos, p)
				pos = p
				continue
			}
		}
		pos++
		for pos < startEnd && asciiClass[s[pos]]&charDigit != 0 {
			pos++
		}
	}
}

type piiReplacer struct {
	s         string
	kind      string
	sess      *Session
	allowlist *compiledConfig
	valid     func(string) bool
	b         strings.Builder
	last      int
	count     int
}

func (r *piiReplacer) onMatch(start, end int) {
	m := r.s[start:end]
	if containsIssuedPlaceholder(m, r.sess) {
		return
	}
	if r.allowlist != nil && r.allowlist.isAllowlisted(m) {
		return
	}
	if r.valid != nil && !r.valid(m) {
		return
	}
	tok := r.sess.placeholder(r.kind, m)
	if tok == m {
		return
	}
	if r.count == 0 {
		r.b.Grow(len(r.s) + 32)
	}
	r.b.WriteString(r.s[r.last:start])
	r.b.WriteString(tok)
	r.last = end
	r.count++
}

func (r *piiReplacer) finish() (string, int) {
	if r.count == 0 {
		return r.s, 0
	}
	r.b.WriteString(r.s[r.last:])
	return r.b.String(), r.count
}

type piiCardReplacer struct {
	s         string
	sess      *Session
	allowlist *compiledConfig
	b         strings.Builder
	last      int
	count     int
}

func (r *piiCardReplacer) onMatch(start, end int) {
	m := r.s[start:end]
	if containsIssuedPlaceholder(m, r.sess) {
		return
	}
	if r.allowlist != nil && r.allowlist.isAllowlisted(m) {
		return
	}
	var rep string
	matched := false
	if validCard(m) {
		if tok := r.sess.placeholder("CARD", m); tok != m {
			rep = tok
			matched = true
		}
	} else {
		for i := len(m) - 1; i > 0; i-- {
			if m[i] != ' ' && m[i] != '-' {
				continue
			}
			sub := m[:i]
			if (r.allowlist == nil || !r.allowlist.isAllowlisted(sub)) && validCard(sub) {
				if tok := r.sess.placeholder("CARD", sub); tok != sub {
					rep = tok + m[i:]
					matched = true
				}
				break
			}
		}
	}
	if !matched {
		return
	}
	if r.count == 0 {
		r.b.Grow(len(r.s) + 32)
	}
	r.b.WriteString(r.s[r.last:start])
	r.b.WriteString(rep)
	r.last = end
	r.count++
}

func (r *piiCardReplacer) finish() (string, int) {
	if r.count == 0 {
		return r.s, 0
	}
	r.b.WriteString(r.s[r.last:])
	return r.b.String(), r.count
}

func replaceEmails(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "EMAIL", sess: sess, allowlist: allow}
	findEmailMatches(s, lo, hi, r.onMatch)
	return r.finish()
}

func replaceSecrets(s string, hints piiHintMask, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "SECRET", sess: sess, allowlist: allow}
	findSecretMatches(s, hints, lo, hi, r.onMatch)
	return r.finish()
}

func replaceCNIDs(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "CN_ID", sess: sess, allowlist: allow, valid: validCNID}
	findCNIDMatches(s, lo, hi, r.onMatch)
	return r.finish()
}

func replaceSSNs(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "SSN", sess: sess, allowlist: allow, valid: validSSN}
	findSSNMatches(s, lo, hi, r.onMatch)
	return r.finish()
}

func replaceCards(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiCardReplacer{s: s, sess: sess, allowlist: allow}
	findCardMatches(s, lo, hi, r.onMatch)
	return r.finish()
}

func replaceCNPhones(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "CN_PHONE", sess: sess, allowlist: allow}
	findCNPhoneMatches(s, lo, hi, r.onMatch)
	return r.finish()
}

func replaceIPv4s(s string, lo, hi int, sess *Session, allow *compiledConfig) (string, int) {
	r := piiReplacer{s: s, kind: "IP", sess: sess, allowlist: allow, valid: validIPv4}
	findIPv4Matches(s, lo, hi, r.onMatch)
	return r.finish()
}

func spanOrFull(sp piiSpan, s string, mutated bool) (int, int) {
	if mutated || sp.hi < 0 {
		return 0, len(s) - 1
	}
	return sp.lo, sp.hi
}

func MaskText(s string, sess *Session) (string, bool) {
	if sess == nil || s == "" {
		return s, false
	}
	if sess.compiled != nil {
		masked, count, _ := maskTextDetailedCompiled(s, sess, sess.compiled, false)
		return masked, count > 0
	}
	if sess.cfg != nil {
		return MaskTextWithConfig(s, sess, *sess.cfg)
	}
	hints, bounds := scanTextPIICandidates(s)
	if hints == 0 {
		return s, false
	}
	changed := false
	if hints&hintEmail != 0 {
		lo, hi := spanOrFull(bounds.email, s, changed)
		if ns, n := replaceEmails(s, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	if hints&hintSecret != 0 {
		lo, hi := spanOrFull(bounds.secret, s, changed)
		if ns, n := replaceSecrets(s, hints, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	if hints&hintCNID != 0 {
		lo, hi := spanOrFull(bounds.cnid, s, changed)
		if ns, n := replaceCNIDs(s, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	if hints&hintSSN != 0 {
		lo, hi := spanOrFull(bounds.ssn, s, changed)
		if ns, n := replaceSSNs(s, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	if hints&hintCard != 0 {
		lo, hi := spanOrFull(bounds.card, s, changed)
		if ns, n := replaceCards(s, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	if hints&hintPhone != 0 {
		lo, hi := spanOrFull(bounds.phone, s, changed)
		if ns, n := replaceCNPhones(s, lo, hi, sess, nil); n > 0 {
			s = ns
			changed = true
		}
	}
	return s, changed
}

func validCNID(s string) bool {
	if len(s) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	check := [11]byte{'1', '0', 'X', '9', '8', '7', '6', '5', '4', '3', '2'}
	sum := 0
	for i := 0; i < 17; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
		sum += int(s[i]-'0') * weights[i]
	}
	last := s[17]
	if last == 'x' {
		last = 'X'
	}
	return last == check[sum%11]
}

func validSSN(s string) bool {
	if len(s) != 11 || s[3] != '-' || s[6] != '-' {
		return false
	}
	area := s[0:3]
	group := s[4:6]
	serial := s[7:11]
	if area == "000" || area == "666" || area[0] == '9' || group == "00" || serial == "0000" {
		return false
	}
	return true
}

func validCard(s string) bool {
	if len(s) == 0 || !unicode.IsDigit(rune(s[0])) || !unicode.IsDigit(rune(s[len(s)-1])) {
		return false
	}
	var digits [20]int
	n := 0
	allSame := true
	var sep byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' {
			if sep != 0 && sep != c {
				return false
			}
			sep = c
			continue
		}
		if c < '0' || c > '9' || n >= 19 {
			return false
		}
		d := int(c - '0')
		if n > 0 && d != digits[0] {
			allSame = false
		}
		digits[n] = d
		n++
	}
	if n < 13 || n > 19 || allSame {
		return false
	}
	first := digits[0]
	if first != 3 && first != 4 && first != 5 && first != 6 && first != 2 {
		return false
	}
	sum := 0
	alt := false
	for i := n - 1; i >= 0; i-- {
		d := digits[i]
		if alt {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
	}
	return sum%10 == 0
}

type piiByteEdit struct {
	start int
	end   int
	repl  []byte
}

func decodeMaskEncode(raw []byte, fn func(v any, sess *Session) (any, bool), sess *Session) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	nv, changed := fn(v, sess)
	if !changed {
		return nil, false
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) + 64)
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(nv); err != nil {
		return nil, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}

func maskStringValue(v any, sess *Session) (any, bool) {
	s, ok := v.(string)
	if !ok {
		return v, false
	}
	return MaskText(s, sess)
}

func scanRawBodyForSession(raw []byte, sess *Session) bool {
	if sess != nil && sess.compiled != nil {
		return scanRawBodyForCompiledConfig(raw, sess.compiled)
	}
	return scanRawBodyPIICandidates(raw)
}

func maskArrayElements(body []byte, valStart, valEnd int, elemMask func(v any, sess *Session) (any, bool), sess *Session, usePrefilter bool, edits *[]piiByteEdit) {
	valRaw := body[valStart:valEnd]
	wire.VisitArraySpans(valRaw, func(elStart, elEnd int) bool {
		elemRaw := valRaw[elStart:elEnd]
		if usePrefilter && !scanRawBodyForSession(elemRaw, sess) {
			return true
		}
		if repl, changed := decodeMaskEncode(elemRaw, elemMask, sess); changed {
			*edits = append(*edits, piiByteEdit{
				start: valStart + elStart,
				end:   valStart + elEnd,
				repl:  repl,
			})
		}
		return true
	})
}

func applyPIIByteEdits(body []byte, edits []piiByteEdit) []byte {
	newLen := len(body)
	for _, e := range edits {
		newLen += len(e.repl) - (e.end - e.start)
	}
	if newLen < 0 {
		newLen = 0
	}
	out := make([]byte, 0, newLen)
	pos := 0
	for _, e := range edits {
		out = append(out, body[pos:e.start]...)
		out = append(out, e.repl...)
		pos = e.end
	}
	out = append(out, body[pos:]...)
	return out
}

func MaskRequestBody(proto wire.Protocol, body []byte, sess *Session) ([]byte, bool) {
	return maskRequestBody(proto, body, sess, true)
}

func maskRequestBody(proto wire.Protocol, body []byte, sess *Session, usePrefilter bool) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	if usePrefilter && !scanRawBodyForSession(body, sess) {
		return body, false
	}
	var backing [32]wire.TopLevelField
	var fields []wire.TopLevelField
	n, overflow, ok := wire.ScanTopLevelFields(body, backing[:])
	if !ok {
		return body, false
	}
	if !overflow {
		fields = backing[:n]
	} else {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return body, false
		}
		fields = obj.Fields
	}

	var edits []piiByteEdit
	for i := range fields {
		f := &fields[i]
		valRaw := body[f.ValStart:f.ValEnd]
		if len(valRaw) == 0 {
			continue
		}
		switch proto {
		case wire.Anthropic:
			switch {
			case f.KeyEqualFold(body, "system"):
				if usePrefilter && !scanRawBodyForSession(valRaw, sess) {
					continue
				}
				switch valRaw[0] {
				case '[':
					maskArrayElements(body, f.ValStart, f.ValEnd, maskAnthropicBlock, sess, usePrefilter, &edits)
				case '"':
					if repl, changed := decodeMaskEncode(valRaw, maskStringValue, sess); changed {
						edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
					}
				}
			case f.KeyEqualFold(body, "messages"):
				if valRaw[0] != '[' || (usePrefilter && !scanRawBodyForSession(valRaw, sess)) {
					continue
				}
				maskArrayElements(body, f.ValStart, f.ValEnd, maskAnthropicMessage, sess, usePrefilter, &edits)
			}
		case wire.Chat:
			if f.KeyEqualFold(body, "messages") && valRaw[0] == '[' && (!usePrefilter || scanRawBodyForSession(valRaw, sess)) {
				maskArrayElements(body, f.ValStart, f.ValEnd, maskChatMessage, sess, usePrefilter, &edits)
			}
		case wire.Responses:
			switch {
			case f.KeyEqualFold(body, "instructions"):
				if valRaw[0] == '"' && (!usePrefilter || scanRawBodyForSession(valRaw, sess)) {
					if repl, changed := decodeMaskEncode(valRaw, maskStringValue, sess); changed {
						edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
					}
				}
			case f.KeyEqualFold(body, "input"):
				if usePrefilter && !scanRawBodyForSession(valRaw, sess) {
					continue
				}
				if valRaw[0] == '[' {
					maskArrayElements(body, f.ValStart, f.ValEnd, maskResponsesInputElem, sess, usePrefilter, &edits)
				} else if repl, changed := decodeMaskEncode(valRaw, maskResponsesInput, sess); changed {
					edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
				}
			}
		case wire.Gemini:
			if f.KeyEqualFold(body, "systeminstruction") || f.KeyEqualFold(body, "system_instruction") || f.KeyEqualFold(body, "contents") {
				if usePrefilter && !scanRawBodyForSession(valRaw, sess) {
					continue
				}
				if valRaw[0] == '[' {
					maskArrayElements(body, f.ValStart, f.ValEnd, maskGeminiContent, sess, usePrefilter, &edits)
				} else if repl, changed := decodeMaskEncode(valRaw, maskGeminiContent, sess); changed {
					edits = append(edits, piiByteEdit{start: f.ValStart, end: f.ValEnd, repl: repl})
				}
			}
		}
	}
	if len(edits) == 0 {
		return body, false
	}
	return applyPIIByteEdits(body, edits), true
}

func maskAnthropicMessage(raw any, sess *Session) (any, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw, false
	}
	changed := false
	for mk, mv := range m {
		if strings.EqualFold(mk, "content") {
			if nv, c := maskAnthropicContent(mv, sess); c {
				m[mk] = nv
				changed = true
			}
		}
	}
	return m, changed
}

func maskChatMessage(raw any, sess *Session) (any, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return raw, false
	}
	changed := false
	for mk, mv := range m {
		switch {
		case strings.EqualFold(mk, "content"):
			if nv, c := maskGenericContent(mv, sess); c {
				m[mk] = nv
				changed = true
			}
		case strings.EqualFold(mk, "tool_calls"):
			if tcs, ok := mv.([]any); ok {
				for j, tcRaw := range tcs {
					tc, ok := tcRaw.(map[string]any)
					if !ok {
						continue
					}
					for tk, tv := range tc {
						if !strings.EqualFold(tk, "function") {
							continue
						}
						fn, ok := tv.(map[string]any)
						if !ok {
							continue
						}
						for fk, fv := range fn {
							if strings.EqualFold(fk, "arguments") {
								if args, ok := fv.(string); ok {
									if na, c := MaskText(args, sess); c {
										fn[fk] = na
										tc[tk] = fn
										tcs[j] = tc
										changed = true
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return m, changed
}

func maskResponsesInputElem(item any, sess *Session) (any, bool) {
	m, ok := item.(map[string]any)
	if !ok {
		return item, false
	}
	return maskResponsesInputItem(m, sess)
}

func maskAnthropicBlock(item any, sess *Session) (any, bool) {
	blk, ok := item.(map[string]any)
	if !ok {
		return item, false
	}
	if isExclusivelyFoldedType(blk, "thinking", "redacted_thinking") {
		return item, false
	}
	changed := false
	for bk, bv := range blk {
		switch {
		case strings.EqualFold(bk, "text"):
			if txt, ok := bv.(string); ok {
				if nt, c := MaskText(txt, sess); c {
					blk[bk] = nt
					changed = true
				}
			}
		case strings.EqualFold(bk, "content"):
			if ni, c := maskAnthropicContent(bv, sess); c {
				blk[bk] = ni
				changed = true
			}
		case strings.EqualFold(bk, "input"):
			if ni, c := maskJSONStrings(bv, sess); c {
				blk[bk] = ni
				changed = true
			}
		case strings.EqualFold(bk, "source"):
			if src, ok := bv.(map[string]any); ok {
				if (hasFoldedType(blk, "document") || hasFoldedType(src, "text")) && !isExclusivelyFoldedType(src, "base64", "url") {
					if ns, c := maskAnthropicDocumentSource(src, sess); c {
						blk[bk] = ns
						changed = true
					}
				}
			}
		}
	}
	return blk, changed
}

func maskGeminiContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			if nv, c := maskGeminiContent(item, sess); c {
				x[i] = nv
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		// external: Gemini thought parts carry cryptographic thoughtSignature and must not be modified.
		for k, val := range x {
			if strings.EqualFold(k, "thought") {
				if b, ok := val.(bool); ok && b {
					return x, false
				}
			}
		}
		changed := false
		for k, val := range x {
			switch {
			case strings.EqualFold(k, "parts"):
				if nv, c := maskGeminiContent(val, sess); c {
					x[k] = nv
					changed = true
				}
			case strings.EqualFold(k, "text"):
				if txt, ok := val.(string); ok {
					if nt, c := MaskText(txt, sess); c {
						x[k] = nt
						changed = true
					}
				}
			case strings.EqualFold(k, "functionCall"), strings.EqualFold(k, "function_call"):
				if fc, ok := val.(map[string]any); ok {
					if args, ok := fc["args"]; ok {
						if na, c := maskJSONStrings(args, sess); c {
							fc["args"] = na
							changed = true
						}
					}
				}
			case strings.EqualFold(k, "functionResponse"), strings.EqualFold(k, "function_response"):
				if fr, ok := val.(map[string]any); ok {
					if resp, ok := fr["response"]; ok {
						if nr, c := maskJSONStrings(resp, sess); c {
							fr["response"] = nr
							changed = true
						}
					}
					if parts, ok := fr["parts"]; ok {
						if np, c := maskGeminiContent(parts, sess); c {
							fr["parts"] = np
							changed = true
						}
					}
				}
			}
		}
		return x, changed
	}
	return v, false
}

func isExclusivelyFoldedType(m map[string]any, skipTypes ...string) bool {
	found := false
	for k, v := range m {
		if !strings.EqualFold(k, "type") {
			continue
		}
		found = true
		s, ok := v.(string)
		if !ok {
			return false
		}
		matched := false
		for _, want := range skipTypes {
			if strings.EqualFold(s, want) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return found
}

func hasFoldedType(m map[string]any, wantTypes ...string) bool {
	for k, v := range m {
		if !strings.EqualFold(k, "type") {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		for _, want := range wantTypes {
			if strings.EqualFold(s, want) {
				return true
			}
		}
	}
	return false
}

func maskAnthropicDocumentSource(src map[string]any, sess *Session) (map[string]any, bool) {
	changed := false
	for sk, sv := range src {
		switch {
		case strings.EqualFold(sk, "data"):
			if txt, ok := sv.(string); ok {
				if nt, c := MaskText(txt, sess); c {
					src[sk] = nt
					changed = true
				}
			}
		case strings.EqualFold(sk, "content"):
			if nc, c := maskAnthropicContent(sv, sess); c {
				src[sk] = nc
				changed = true
			}
		}
	}
	return src, changed
}

func maskAnthropicContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			if nb, c := maskAnthropicBlock(item, sess); c {
				x[i] = nb
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}

func maskGenericContent(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			blk, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if isExclusivelyFoldedType(blk, "thinking", "reasoning") {
				continue
			}
			for bk, bv := range blk {
				if strings.EqualFold(bk, "text") {
					if txt, ok := bv.(string); ok {
						if nt, c := MaskText(txt, sess); c {
							blk[bk] = nt
							x[i] = blk
							changed = true
						}
					}
				}
			}
		}
		return x, changed
	}
	return v, false
}

func maskResponsesInput(v any, sess *Session) (any, bool) {
	switch x := v.(type) {
	case string:
		return MaskText(x, sess)
	case map[string]any:
		return maskResponsesInputItem(x, sess)
	case []any:
		changed := false
		for i, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if nm, c := maskResponsesInputItem(m, sess); c {
				x[i] = nm
				changed = true
			}
		}
		return x, changed
	}
	return v, false
}

func maskResponsesInputItem(m map[string]any, sess *Session) (map[string]any, bool) {
	if isExclusivelyFoldedType(m, "reasoning") {
		return m, false
	}
	changed := false
	for mk, mv := range m {
		switch {
		case strings.EqualFold(mk, "arguments"):
			if na, c := maskJSONStrings(mv, sess); c {
				m[mk] = na
				changed = true
			}
		case strings.EqualFold(mk, "input"):
			if ni, c := maskJSONStrings(mv, sess); c {
				m[mk] = ni
				changed = true
			}
		case strings.EqualFold(mk, "output"):
			if no, c := maskGenericContent(mv, sess); c {
				m[mk] = no
				changed = true
			}
		case strings.EqualFold(mk, "content"):
			if nc, c := maskGenericContent(mv, sess); c {
				m[mk] = nc
				changed = true
			}
		}
	}
	return m, changed
}

func maskJSONStrings(v any, sess *Session) (any, bool) {
	if s, ok := v.(string); ok {
		return MaskText(s, sess)
	}
	type frame struct {
		slice []any
		obj   map[string]any
	}
	var stack []frame
	switch x := v.(type) {
	case []any:
		stack = append(stack, frame{slice: x})
	case map[string]any:
		stack = append(stack, frame{obj: x})
	default:
		return v, false
	}
	changed := false
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur.slice != nil {
			for i, elem := range cur.slice {
				switch e := elem.(type) {
				case string:
					if ns, c := MaskText(e, sess); c {
						cur.slice[i] = ns
						changed = true
					}
				case []any:
					stack = append(stack, frame{slice: e})
				case map[string]any:
					stack = append(stack, frame{obj: e})
				}
			}
			continue
		}
		for k, val := range cur.obj {
			switch e := val.(type) {
			case string:
				if ns, c := MaskText(e, sess); c {
					cur.obj[k] = ns
					changed = true
				}
			case []any:
				stack = append(stack, frame{slice: e})
			case map[string]any:
				stack = append(stack, frame{obj: e})
			}
		}
	}
	return v, changed
}
