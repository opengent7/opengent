package pii

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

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
	tok := r.sess.placeholder(r.kind, strings.Clone(m))
	if tok == m {
		return
	}
	if r.count == 0 {
		growCap := len(r.s)
		if growCap > maxMaskPreallocBytes {
			growCap = maxMaskPreallocBytes
		}
		r.b.Grow(growCap + 32)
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
		if tok := r.sess.placeholder("CARD", strings.Clone(m)); tok != m {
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
				if tok := r.sess.placeholder("CARD", strings.Clone(sub)); tok != sub {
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
		growCap := len(r.s)
		if growCap > maxMaskPreallocBytes {
			growCap = maxMaskPreallocBytes
		}
		r.b.Grow(growCap + 32)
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

func decodeMaskEncodeCanonical(raw []byte, fn func(v any, sess *Session) (any, bool), sess *Session) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	nv, _ := fn(v, sess)
	var buf bytes.Buffer
	growCap := len(raw)
	if growCap > maxMaskPreallocBytes {
		growCap = maxMaskPreallocBytes
	}
	buf.Grow(growCap + 64)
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

const (
	jsonHexLower    = "0123456789abcdef"
	maxRawMaskDepth = 64
)

func bytesAsTempString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b)) //nolint:gosec // read-only view; matched tokens are cloned before storing in Session
}

func parseMaskHex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for i := range 4 {
		c := b[i]
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			return 0, false
		}
		r = (r << 4) | v
	}
	return r, true
}

func appendUnescapedJSONStringFast(dst []byte, raw []byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return dst, false
	}
	inner := raw[1 : len(raw)-1]
	validUTF8 := utf8.Valid(inner)
	n := len(inner)
	for i := 0; i < n; {
		bs := bytes.IndexByte(inner[i:], '\\')
		plainEnd := n
		if bs >= 0 {
			plainEnd = i + bs
		}
		if plainEnd > i {
			chunk := inner[i:plainEnd]
			if validUTF8 {
				dst = append(dst, chunk...)
			} else {
				for j := 0; j < len(chunk); {
					r, sz := utf8.DecodeRune(chunk[j:])
					if r == utf8.RuneError && sz == 1 {
						dst = utf8.AppendRune(dst, utf8.RuneError)
						j++
						continue
					}
					dst = append(dst, chunk[j:j+sz]...)
					j += sz
				}
			}
			i = plainEnd
			if i >= n {
				break
			}
		}
		if i+1 >= n {
			return dst, false
		}
		switch inner[i+1] {
		case '"', '\\', '/':
			dst = append(dst, inner[i+1])
			i += 2
		case 'b':
			dst = append(dst, '\b')
			i += 2
		case 'f':
			dst = append(dst, '\f')
			i += 2
		case 'n':
			dst = append(dst, '\n')
			i += 2
		case 'r':
			dst = append(dst, '\r')
			i += 2
		case 't':
			dst = append(dst, '\t')
			i += 2
		case 'u':
			if i+6 > n {
				return dst, false
			}
			r1, ok := parseMaskHex4(inner[i+2 : i+6])
			if !ok {
				return dst, false
			}
			i += 6
			r := r1
			if utf16.IsSurrogate(r1) {
				r = utf8.RuneError
				if i+6 <= n && inner[i] == '\\' && inner[i+1] == 'u' {
					if r2, ok2 := parseMaskHex4(inner[i+2 : i+6]); ok2 {
						if dec := utf16.DecodeRune(r1, r2); dec != utf8.RuneError {
							r = dec
							i += 6
						}
					}
				}
			}
			dst = utf8.AppendRune(dst, r)
		default:
			return dst, false
		}
	}
	return dst, true
}

func appendJSONStringFast(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c < utf8.RuneSelf && c != '"' && c != '\\' {
			i++
			continue
		}
		if c < utf8.RuneSelf {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			switch c {
			case '"':
				dst = append(dst, '\\', '"')
			case '\\':
				dst = append(dst, '\\', '\\')
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', jsonHexLower[c>>4], jsonHexLower[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
			start = i
			continue
		}
		if r == '\u2028' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\u2028`...)
			i += sz
			start = i
			continue
		}
		if r == '\u2029' {
			if start < i {
				dst = append(dst, s[start:i]...)
			}
			dst = append(dst, `\u2029`...)
			i += sz
			start = i
			continue
		}
		i += sz
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	dst = append(dst, '"')
	return dst
}

func appendJSONBytesFast(dst []byte, b []byte) []byte {
	return appendJSONStringFast(dst, bytesAsTempString(b))
}

func scanObjectFieldsInto(raw []byte, stackBuf []wire.TopLevelField) ([]wire.TopLevelField, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(raw, stackBuf)
	if !ok {
		return nil, false
	}
	if !overflow {
		return stackBuf[:n], true
	}
	obj, ok := wire.ParseTopLevelObject(raw)
	if !ok {
		return nil, false
	}
	return obj.Fields, true
}

func decodeFieldKeyRaw(raw []byte, f *wire.TopLevelField) (string, bool) {
	if !f.HasEscape {
		return string(raw[f.KeyStart+1 : f.KeyEnd-1]), true
	}
	var s string
	if json.Unmarshal(raw[f.KeyStart:f.KeyEnd], &s) != nil {
		return "", false
	}
	return s, true
}

func hasDuplicateExactFoldedKey(raw []byte, fields []wire.TopLevelField, lowerTarget string) bool {
	firstIdx := -1
	for i := range fields {
		if !fields[i].KeyEqualFold(raw, lowerTarget) {
			continue
		}
		if firstIdx < 0 {
			firstIdx = i
			continue
		}
		kCur, okCur := decodeFieldKeyRaw(raw, &fields[i])
		if !okCur {
			return true
		}
		for j := firstIdx; j < i; j++ {
			if !fields[j].KeyEqualFold(raw, lowerTarget) {
				continue
			}
			kPrev, okPrev := decodeFieldKeyRaw(raw, &fields[j])
			if !okPrev || kPrev == kCur {
				return true
			}
		}
	}
	return false
}

func isExclusivelyFoldedTypeRaw(raw []byte, fields []wire.TopLevelField, skipTypes ...string) (bool, bool) {
	found := false
	seenCount := 0
	allMatch := true
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(raw, "type") {
			continue
		}
		found = true
		seenCount++
		val := raw[f.ValStart:f.ValEnd]
		if len(val) < 2 || val[0] != '"' {
			allMatch = false
			continue
		}
		matched := false
		for _, want := range skipTypes {
			if wire.JSONStringEqualFold(val, want) {
				matched = true
				break
			}
		}
		if !matched {
			allMatch = false
		}
	}
	if seenCount > 1 && hasDuplicateExactFoldedKey(raw, fields, "type") {
		return false, true
	}
	return found && allMatch, false
}

func hasFoldedTypeRaw(raw []byte, fields []wire.TopLevelField, wantTypes ...string) bool {
	for i := range fields {
		f := &fields[i]
		if !f.KeyEqualFold(raw, "type") {
			continue
		}
		val := raw[f.ValStart:f.ValEnd]
		if len(val) < 2 || val[0] != '"' {
			continue
		}
		for _, want := range wantTypes {
			if wire.JSONStringEqualFold(val, want) {
				return true
			}
		}
	}
	return false
}

type rawMaskCtx struct {
	body         []byte
	sess         *Session
	usePrefilter bool
	edits        []piiByteEdit
	unescBuf     []byte
}

func (c *rawMaskCtx) clearScratch() {
	if cap(c.unescBuf) > 0 {
		clear(c.unescBuf[:cap(c.unescBuf)])
	}
	c.unescBuf = nil
}

func (c *rawMaskCtx) ensureUnescCap(need int) {
	if cap(c.unescBuf) >= need {
		return
	}
	if cap(c.unescBuf) > 0 {
		clear(c.unescBuf[:cap(c.unescBuf)])
	}
	c.unescBuf = make([]byte, 0, need)
}

func (c *rawMaskCtx) fallbackDecodeMaskEncodeCanonical(start, end int, fn func(v any, sess *Session) (any, bool)) {
	if repl, ok := decodeMaskEncodeCanonical(c.body[start:end], fn, c.sess); ok {
		c.edits = append(c.edits, piiByteEdit{start: start, end: end, repl: repl})
	}
}

const maxMaskPreallocBytes = 64 << 20

func addBoundedMaskCap(acc, delta int) int {
	if acc < 0 {
		acc = 0
	}
	if delta <= 0 {
		if acc > maxMaskPreallocBytes {
			return maxMaskPreallocBytes
		}
		return acc
	}
	if acc >= maxMaskPreallocBytes || delta >= maxMaskPreallocBytes-acc {
		return maxMaskPreallocBytes
	}
	return acc + delta
}

func (c *rawMaskCtx) maskRawString(start, end int) {
	raw := c.body[start:end]
	if len(raw) <= 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return
	}
	if c.usePrefilter && !scanRawBodyForSession(raw, c.sess) {
		return
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if utf8.Valid(inner) {
			masked, changed := MaskText(bytesAsTempString(inner), c.sess)
			if !changed {
				return
			}
			repl := make([]byte, 0, addBoundedMaskCap(len(masked), 16))
			repl = appendJSONStringFast(repl, masked)
			c.edits = append(c.edits, piiByteEdit{start: start, end: end, repl: repl})
			return
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return
		}
		masked, changed := MaskText(s, c.sess)
		if !changed {
			return
		}
		repl := make([]byte, 0, addBoundedMaskCap(len(masked), 16))
		repl = appendJSONStringFast(repl, masked)
		c.edits = append(c.edits, piiByteEdit{start: start, end: end, repl: repl})
		return
	}
	c.ensureUnescCap(len(inner))
	unesc, ok := appendUnescapedJSONStringFast(c.unescBuf[:0], raw)
	if !ok {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskStringValue)
		return
	}
	c.unescBuf = unesc
	masked, changed := MaskText(bytesAsTempString(unesc), c.sess)
	if !changed {
		return
	}
	repl := make([]byte, 0, addBoundedMaskCap(len(masked), 32))
	repl = appendJSONStringFast(repl, masked)
	c.edits = append(c.edits, piiByteEdit{start: start, end: end, repl: repl})
}

func (c *rawMaskCtx) walkAllJSONStrings(start, end, depth int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if c.usePrefilter && !scanRawBodyForSession(raw, c.sess) {
		return
	}
	switch raw[0] {
	case '"':
		c.maskRawString(start, end)
	case '[':
		if depth >= maxRawMaskDepth {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskJSONStrings)
			return
		}
		wire.VisitArraySpans(raw, func(elStart, elEnd int) bool {
			c.walkAllJSONStrings(start+elStart, start+elEnd, depth+1)
			return true
		})
	case '{':
		if depth >= maxRawMaskDepth {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskJSONStrings)
			return
		}
		wire.VisitObjectFields(raw, func(f wire.TopLevelField) bool {
			c.walkAllJSONStrings(start+f.ValStart, start+f.ValEnd, depth+1)
			return true
		})
	}
}

func (c *rawMaskCtx) walkGenericContent(start, end int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if c.usePrefilter && !scanRawBodyForSession(raw, c.sess) {
		return
	}
	switch raw[0] {
	case '"':
		c.maskRawString(start, end)
	case '[':
		wire.VisitArraySpans(raw, func(elStart, elEnd int) bool {
			elemStart := start + elStart
			elemEnd := start + elEnd
			elemRaw := c.body[elemStart:elemEnd]
			if len(elemRaw) == 0 || elemRaw[0] != '{' {
				return true
			}
			if c.usePrefilter && !scanRawBodyForSession(elemRaw, c.sess) {
				return true
			}
			var backing [16]wire.TopLevelField
			fields, ok := scanObjectFieldsInto(elemRaw, backing[:])
			if !ok {
				c.fallbackDecodeMaskEncodeCanonical(elemStart, elemEnd, func(v any, sess *Session) (any, bool) {
					nv, chg := maskGenericContent([]any{v}, sess)
					if !chg {
						return v, false
					}
					return nv.([]any)[0], true
				})
				return true
			}
			skip, dupType := isExclusivelyFoldedTypeRaw(elemRaw, fields, "thinking", "reasoning")
			if dupType || hasDuplicateExactFoldedKey(elemRaw, fields, "text") {
				c.fallbackDecodeMaskEncodeCanonical(elemStart, elemEnd, func(v any, sess *Session) (any, bool) {
					nv, chg := maskGenericContent([]any{v}, sess)
					if !chg {
						return v, false
					}
					return nv.([]any)[0], true
				})
				return true
			}
			if skip {
				return true
			}
			for i := range fields {
				f := &fields[i]
				if f.KeyEqualFold(elemRaw, "text") && f.ValStart < f.ValEnd && elemRaw[f.ValStart] == '"' {
					c.maskRawString(elemStart+f.ValStart, elemStart+f.ValEnd)
				}
			}
			return true
		})
	}
}

func (c *rawMaskCtx) walkAnthropicDocumentSource(start, end, depth int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if raw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(raw, c.sess)) {
		return
	}
	var backing [16]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(raw, backing[:])
	if !ok || hasDuplicateExactFoldedKey(raw, fields, "data") || hasDuplicateExactFoldedKey(raw, fields, "content") {
		c.fallbackDecodeMaskEncodeCanonical(start, end, func(v any, sess *Session) (any, bool) {
			src, ok := v.(map[string]any)
			if !ok {
				return v, false
			}
			return maskAnthropicDocumentSource(src, sess)
		})
		return
	}
	for i := range fields {
		f := &fields[i]
		if f.ValStart >= f.ValEnd {
			continue
		}
		switch {
		case f.KeyEqualFold(raw, "data"):
			if raw[f.ValStart] == '"' {
				c.maskRawString(start+f.ValStart, start+f.ValEnd)
			}
		case f.KeyEqualFold(raw, "content"):
			c.walkAnthropicContent(start+f.ValStart, start+f.ValEnd, depth+1)
		}
	}
}

func (c *rawMaskCtx) walkAnthropicBlock(start, end, depth int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if raw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(raw, c.sess)) {
		return
	}
	if depth >= maxRawMaskDepth {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicBlock)
		return
	}
	var backing [16]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(raw, backing[:])
	if !ok {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicBlock)
		return
	}
	skip, dupType := isExclusivelyFoldedTypeRaw(raw, fields, "thinking", "redacted_thinking")
	if dupType {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicBlock)
		return
	}
	if skip {
		return
	}
	var seenTarget uint8
	hasDupTarget := false
	for i := range fields {
		f := &fields[i]
		var bit uint8
		var name string
		switch {
		case f.KeyEqualFold(raw, "text"):
			bit, name = 1<<0, "text"
		case f.KeyEqualFold(raw, "content"):
			bit, name = 1<<1, "content"
		case f.KeyEqualFold(raw, "input"):
			bit, name = 1<<2, "input"
		case f.KeyEqualFold(raw, "source"):
			bit, name = 1<<3, "source"
		default:
			continue
		}
		if seenTarget&bit != 0 && hasDuplicateExactFoldedKey(raw, fields, name) {
			hasDupTarget = true
			break
		}
		seenTarget |= bit
	}
	if hasDupTarget {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicBlock)
		return
	}
	hasDocType := hasFoldedTypeRaw(raw, fields, "document")
	for i := range fields {
		f := &fields[i]
		if f.ValStart >= f.ValEnd {
			continue
		}
		switch {
		case f.KeyEqualFold(raw, "text"):
			if raw[f.ValStart] == '"' {
				c.maskRawString(start+f.ValStart, start+f.ValEnd)
			}
		case f.KeyEqualFold(raw, "content"):
			c.walkAnthropicContent(start+f.ValStart, start+f.ValEnd, depth+1)
		case f.KeyEqualFold(raw, "input"):
			c.walkAllJSONStrings(start+f.ValStart, start+f.ValEnd, depth+1)
		case f.KeyEqualFold(raw, "source"):
			srcStart := start + f.ValStart
			srcEnd := start + f.ValEnd
			srcRaw := c.body[srcStart:srcEnd]
			if srcRaw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(srcRaw, c.sess)) {
				continue
			}
			var srcBacking [16]wire.TopLevelField
			srcFields, srcOK := scanObjectFieldsInto(srcRaw, srcBacking[:])
			if !srcOK {
				c.fallbackDecodeMaskEncodeCanonical(srcStart, srcEnd, func(v any, sess *Session) (any, bool) {
					src, ok := v.(map[string]any)
					if !ok {
						return v, false
					}
					if (hasDocType || hasFoldedType(src, "text")) && !isExclusivelyFoldedType(src, "base64", "url") {
						return maskAnthropicDocumentSource(src, sess)
					}
					return v, false
				})
				continue
			}
			skipSrc, dupSrcType := isExclusivelyFoldedTypeRaw(srcRaw, srcFields, "base64", "url")
			if dupSrcType {
				c.fallbackDecodeMaskEncodeCanonical(srcStart, srcEnd, func(v any, sess *Session) (any, bool) {
					src, ok := v.(map[string]any)
					if !ok {
						return v, false
					}
					if (hasDocType || hasFoldedType(src, "text")) && !isExclusivelyFoldedType(src, "base64", "url") {
						return maskAnthropicDocumentSource(src, sess)
					}
					return v, false
				})
				continue
			}
			if (hasDocType || hasFoldedTypeRaw(srcRaw, srcFields, "text")) && !skipSrc {
				c.walkAnthropicDocumentSource(srcStart, srcEnd, depth+1)
			}
		}
	}
}

func (c *rawMaskCtx) walkAnthropicContent(start, end, depth int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if c.usePrefilter && !scanRawBodyForSession(raw, c.sess) {
		return
	}
	switch raw[0] {
	case '"':
		c.maskRawString(start, end)
	case '[':
		if depth >= maxRawMaskDepth {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicContent)
			return
		}
		wire.VisitArraySpans(raw, func(elStart, elEnd int) bool {
			c.walkAnthropicBlock(start+elStart, start+elEnd, depth+1)
			return true
		})
	}
}

func (c *rawMaskCtx) tryWalkSimpleAnthropicBlockAt(pos int) (int, bool) {
	body := c.body
	n := len(body)
	if pos >= n || body[pos] != '{' {
		return 0, false
	}
	p := wire.SkipJSONSpace(body, pos+1)
	if p >= n || body[p] != '"' {
		return 0, false
	}
	k1End, k1Esc, k1NonASCII, ok := wire.ScanJSONStringMeta(body, p)
	if !ok || k1Esc || k1NonASCII || string(body[p+1:k1End-1]) != "type" {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, k1End)
	if p >= n || body[p] != ':' {
		return 0, false
	}
	v1Start := wire.SkipJSONSpace(body, p+1)
	v1End, v1Esc, v1NonASCII, ok := wire.ScanJSONStringMeta(body, v1Start)
	if !ok || v1Esc || v1NonASCII || string(body[v1Start+1:v1End-1]) != "text" {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, v1End)
	if p >= n || body[p] != ',' {
		return 0, false
	}
	k2Start := wire.SkipJSONSpace(body, p+1)
	k2End, k2Esc, k2NonASCII, ok := wire.ScanJSONStringMeta(body, k2Start)
	if !ok || k2Esc || k2NonASCII || string(body[k2Start+1:k2End-1]) != "text" {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, k2End)
	if p >= n || body[p] != ':' {
		return 0, false
	}
	v2Start := wire.SkipJSONSpace(body, p+1)
	if v2Start >= n || body[v2Start] != '"' {
		return 0, false
	}
	v2End, ok := wire.SkipJSONValue(body, v2Start)
	if !ok {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, v2End)
	if p >= n || body[p] != '}' {
		return 0, false
	}
	c.maskRawString(v2Start, v2End)
	return p + 1, true
}

func (c *rawMaskCtx) tryWalkSimpleAnthropicMessageAt(pos int) (int, bool) {
	body := c.body
	n := len(body)
	if pos >= n || body[pos] != '{' {
		return 0, false
	}
	p := wire.SkipJSONSpace(body, pos+1)
	if p >= n || body[p] != '"' {
		return 0, false
	}
	k1End, k1Esc, k1NonASCII, ok := wire.ScanJSONStringMeta(body, p)
	if !ok || k1Esc || k1NonASCII || string(body[p+1:k1End-1]) != "role" {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, k1End)
	if p >= n || body[p] != ':' {
		return 0, false
	}
	v1Start := wire.SkipJSONSpace(body, p+1)
	v1End, ok := wire.SkipJSONValue(body, v1Start)
	if !ok {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, v1End)
	if p >= n || body[p] != ',' {
		return 0, false
	}
	k2Start := wire.SkipJSONSpace(body, p+1)
	k2End, k2Esc, k2NonASCII, ok := wire.ScanJSONStringMeta(body, k2Start)
	if !ok || k2Esc || k2NonASCII || string(body[k2Start+1:k2End-1]) != "content" {
		return 0, false
	}
	p = wire.SkipJSONSpace(body, k2End)
	if p >= n || body[p] != ':' {
		return 0, false
	}
	v2Start := wire.SkipJSONSpace(body, p+1)
	if v2Start >= n {
		return 0, false
	}
	switch body[v2Start] {
	case '"':
		v2End, ok := wire.SkipJSONValue(body, v2Start)
		if !ok {
			return 0, false
		}
		p = wire.SkipJSONSpace(body, v2End)
		if p >= n || body[p] != '}' {
			return 0, false
		}
		c.maskRawString(v2Start, v2End)
		return p + 1, true
	case '[':
		ap := wire.SkipJSONSpace(body, v2Start+1)
		if ap >= n {
			return 0, false
		}
		if body[ap] == ']' {
			p = wire.SkipJSONSpace(body, ap+1)
			if p >= n || body[p] != '}' {
				return 0, false
			}
			return p + 1, true
		}
		for {
			if nextPos, fastOK := c.tryWalkSimpleAnthropicBlockAt(ap); fastOK {
				ap = wire.SkipJSONSpace(body, nextPos)
			} else {
				elEnd, ok := wire.SkipJSONValue(body, ap)
				if !ok {
					return 0, false
				}
				c.walkAnthropicBlock(ap, elEnd, 1)
				ap = wire.SkipJSONSpace(body, elEnd)
			}
			if ap >= n {
				return 0, false
			}
			if body[ap] == ',' {
				ap = wire.SkipJSONSpace(body, ap+1)
				continue
			}
			if body[ap] == ']' {
				p = wire.SkipJSONSpace(body, ap+1)
				for p < n && body[p] == ',' {
					fkStart := wire.SkipJSONSpace(body, p+1)
					fkEnd, fkEsc, fkNonASCII, ok := wire.ScanJSONStringMeta(body, fkStart)
					if !ok {
						return 0, false
					}
					p = wire.SkipJSONSpace(body, fkEnd)
					if p >= n || body[p] != ':' {
						return 0, false
					}
					fvStart := wire.SkipJSONSpace(body, p+1)
					fvEnd, ok := wire.SkipJSONValue(body, fvStart)
					if !ok {
						return 0, false
					}
					f := wire.TopLevelField{
						KeyStart:    fkStart,
						KeyEnd:      fkEnd,
						ValStart:    fvStart,
						ValEnd:      fvEnd,
						HasEscape:   fkEsc,
						HasNonASCII: fkNonASCII,
					}
					if f.KeyEqualFold(body, "content") {
						c.walkAnthropicContent(fvStart, fvEnd, 0)
					}
					p = wire.SkipJSONSpace(body, fvEnd)
				}
				if p >= n || body[p] != '}' {
					return 0, false
				}
				return p + 1, true
			}
			return 0, false
		}
	default:
		return 0, false
	}
}

func (c *rawMaskCtx) walkAnthropicMessagesArray(arrStart, arrEnd int) {
	body := c.body
	p := wire.SkipJSONSpace(body, arrStart+1)
	if p >= arrEnd || body[p] == ']' {
		return
	}
	for p < arrEnd {
		if nextPos, ok := c.tryWalkSimpleAnthropicMessageAt(p); ok {
			p = wire.SkipJSONSpace(body, nextPos)
		} else {
			elEnd, ok := wire.SkipJSONValue(body, p)
			if !ok {
				return
			}
			c.walkAnthropicMessage(p, elEnd)
			p = wire.SkipJSONSpace(body, elEnd)
		}
		if p >= arrEnd || body[p] != ',' {
			return
		}
		p = wire.SkipJSONSpace(body, p+1)
	}
}

func (c *rawMaskCtx) walkAnthropicMessage(start, end int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if raw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(raw, c.sess)) {
		return
	}
	var backing [16]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(raw, backing[:])
	if !ok || hasDuplicateExactFoldedKey(raw, fields, "content") {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskAnthropicMessage)
		return
	}
	for i := range fields {
		f := &fields[i]
		if f.KeyEqualFold(raw, "content") {
			c.walkAnthropicContent(start+f.ValStart, start+f.ValEnd, 0)
		}
	}
}

func (c *rawMaskCtx) walkChatMessage(start, end int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if raw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(raw, c.sess)) {
		return
	}
	var backing [16]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(raw, backing[:])
	if !ok || hasDuplicateExactFoldedKey(raw, fields, "content") || hasDuplicateExactFoldedKey(raw, fields, "tool_calls") {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskChatMessage)
		return
	}
	for i := range fields {
		f := &fields[i]
		if f.ValStart >= f.ValEnd {
			continue
		}
		switch {
		case f.KeyEqualFold(raw, "content"):
			c.walkGenericContent(start+f.ValStart, start+f.ValEnd)
		case f.KeyEqualFold(raw, "tool_calls"):
			tcsStart := start + f.ValStart
			tcsEnd := start + f.ValEnd
			tcsRaw := c.body[tcsStart:tcsEnd]
			if tcsRaw[0] != '[' || (c.usePrefilter && !scanRawBodyForSession(tcsRaw, c.sess)) {
				continue
			}
			wire.VisitArraySpans(tcsRaw, func(elStart, elEnd int) bool {
				tcStart := tcsStart + elStart
				tcEnd := tcsStart + elEnd
				tcRaw := c.body[tcStart:tcEnd]
				if len(tcRaw) == 0 || tcRaw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(tcRaw, c.sess)) {
					return true
				}
				var tcBacking [12]wire.TopLevelField
				tcFields, tcOK := scanObjectFieldsInto(tcRaw, tcBacking[:])
				if !tcOK || hasDuplicateExactFoldedKey(tcRaw, tcFields, "function") {
					c.fallbackDecodeMaskEncodeCanonical(tcStart, tcEnd, func(v any, sess *Session) (any, bool) {
						nv, chg := maskChatMessage(map[string]any{"tool_calls": []any{v}}, sess)
						if !chg {
							return v, false
						}
						return nv.(map[string]any)["tool_calls"].([]any)[0], true
					})
					return true
				}
				for j := range tcFields {
					tf := &tcFields[j]
					if !tf.KeyEqualFold(tcRaw, "function") || tf.ValStart >= tf.ValEnd {
						continue
					}
					fnStart := tcStart + tf.ValStart
					fnEnd := tcStart + tf.ValEnd
					fnRaw := c.body[fnStart:fnEnd]
					if fnRaw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(fnRaw, c.sess)) {
						continue
					}
					var fnBacking [8]wire.TopLevelField
					fnFields, fnOK := scanObjectFieldsInto(fnRaw, fnBacking[:])
					if !fnOK || hasDuplicateExactFoldedKey(fnRaw, fnFields, "arguments") {
						c.fallbackDecodeMaskEncodeCanonical(fnStart, fnEnd, func(v any, sess *Session) (any, bool) {
							fn, ok := v.(map[string]any)
							if !ok {
								return v, false
							}
							changed := false
							for fk, fv := range fn {
								if strings.EqualFold(fk, "arguments") {
									if args, ok := fv.(string); ok {
										if na, chg := MaskText(args, sess); chg {
											fn[fk] = na
											changed = true
										}
									}
								}
							}
							return fn, changed
						})
						continue
					}
					for k := range fnFields {
						ff := &fnFields[k]
						if ff.KeyEqualFold(fnRaw, "arguments") && ff.ValStart < ff.ValEnd && fnRaw[ff.ValStart] == '"' {
							c.maskRawString(fnStart+ff.ValStart, fnStart+ff.ValEnd)
						}
					}
				}
				return true
			})
		}
	}
}

func (c *rawMaskCtx) walkResponsesInputItem(start, end int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if raw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(raw, c.sess)) {
		return
	}
	var backing [16]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(raw, backing[:])
	if !ok {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskResponsesInputElem)
		return
	}
	skip, dupType := isExclusivelyFoldedTypeRaw(raw, fields, "reasoning")
	if dupType {
		c.fallbackDecodeMaskEncodeCanonical(start, end, maskResponsesInputElem)
		return
	}
	if skip {
		return
	}
	var seenTarget uint8
	for i := range fields {
		f := &fields[i]
		var bit uint8
		var name string
		switch {
		case f.KeyEqualFold(raw, "arguments"):
			bit, name = 1<<0, "arguments"
		case f.KeyEqualFold(raw, "input"):
			bit, name = 1<<1, "input"
		case f.KeyEqualFold(raw, "output"):
			bit, name = 1<<2, "output"
		case f.KeyEqualFold(raw, "content"):
			bit, name = 1<<3, "content"
		default:
			continue
		}
		if seenTarget&bit != 0 && hasDuplicateExactFoldedKey(raw, fields, name) {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskResponsesInputElem)
			return
		}
		seenTarget |= bit
	}
	for i := range fields {
		f := &fields[i]
		if f.ValStart >= f.ValEnd {
			continue
		}
		switch {
		case f.KeyEqualFold(raw, "arguments"):
			c.walkAllJSONStrings(start+f.ValStart, start+f.ValEnd, 0)
		case f.KeyEqualFold(raw, "input"):
			c.walkAllJSONStrings(start+f.ValStart, start+f.ValEnd, 0)
		case f.KeyEqualFold(raw, "output"):
			c.walkGenericContent(start+f.ValStart, start+f.ValEnd)
		case f.KeyEqualFold(raw, "content"):
			c.walkGenericContent(start+f.ValStart, start+f.ValEnd)
		}
	}
}

func (c *rawMaskCtx) walkGeminiContent(start, end, depth int) {
	if start >= end {
		return
	}
	raw := c.body[start:end]
	if c.usePrefilter && !scanRawBodyForSession(raw, c.sess) {
		return
	}
	switch raw[0] {
	case '"':
		c.maskRawString(start, end)
	case '[':
		if depth >= maxRawMaskDepth {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskGeminiContent)
			return
		}
		wire.VisitArraySpans(raw, func(elStart, elEnd int) bool {
			c.walkGeminiContent(start+elStart, start+elEnd, depth+1)
			return true
		})
	case '{':
		if depth >= maxRawMaskDepth {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskGeminiContent)
			return
		}
		var backing [16]wire.TopLevelField
		fields, ok := scanObjectFieldsInto(raw, backing[:])
		if !ok {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskGeminiContent)
			return
		}
		thoughtCount := 0
		isThought := false
		for i := range fields {
			f := &fields[i]
			if !f.KeyEqualFold(raw, "thought") {
				continue
			}
			thoughtCount++
			if bytes.Equal(raw[f.ValStart:f.ValEnd], []byte("true")) {
				isThought = true
			}
		}
		if thoughtCount > 1 && hasDuplicateExactFoldedKey(raw, fields, "thought") {
			c.fallbackDecodeMaskEncodeCanonical(start, end, maskGeminiContent)
			return
		}
		if isThought {
			return
		}
		var seenTarget uint8
		for i := range fields {
			f := &fields[i]
			var bit uint8
			var name string
			switch {
			case f.KeyEqualFold(raw, "parts"):
				bit, name = 1<<0, "parts"
			case f.KeyEqualFold(raw, "text"):
				bit, name = 1<<1, "text"
			case f.KeyEqualFold(raw, "functioncall"):
				bit, name = 1<<2, "functioncall"
			case f.KeyEqualFold(raw, "function_call"):
				bit, name = 1<<3, "function_call"
			case f.KeyEqualFold(raw, "functionresponse"):
				bit, name = 1<<4, "functionresponse"
			case f.KeyEqualFold(raw, "function_response"):
				bit, name = 1<<5, "function_response"
			default:
				continue
			}
			if seenTarget&bit != 0 && hasDuplicateExactFoldedKey(raw, fields, name) {
				c.fallbackDecodeMaskEncodeCanonical(start, end, maskGeminiContent)
				return
			}
			seenTarget |= bit
		}
		for i := range fields {
			f := &fields[i]
			if f.ValStart >= f.ValEnd {
				continue
			}
			switch {
			case f.KeyEqualFold(raw, "parts"):
				c.walkGeminiContent(start+f.ValStart, start+f.ValEnd, depth+1)
			case f.KeyEqualFold(raw, "text"):
				if raw[f.ValStart] == '"' {
					c.maskRawString(start+f.ValStart, start+f.ValEnd)
				}
			case f.KeyEqualFold(raw, "functioncall"), f.KeyEqualFold(raw, "function_call"):
				fcStart := start + f.ValStart
				fcEnd := start + f.ValEnd
				fcRaw := c.body[fcStart:fcEnd]
				if fcRaw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(fcRaw, c.sess)) {
					continue
				}
				var fcBacking [8]wire.TopLevelField
				fcFields, fcOK := scanObjectFieldsInto(fcRaw, fcBacking[:])
				if !fcOK || hasDuplicateExactFoldedKey(fcRaw, fcFields, "args") {
					c.fallbackDecodeMaskEncodeCanonical(fcStart, fcEnd, func(v any, sess *Session) (any, bool) {
						fc, ok := v.(map[string]any)
						if !ok {
							return v, false
						}
						if args, ok := fc["args"]; ok {
							if na, chg := maskJSONStrings(args, sess); chg {
								fc["args"] = na
								return fc, true
							}
						}
						return v, false
					})
					continue
				}
				for j := range fcFields {
					fcf := &fcFields[j]
					if fcf.KeyEquals(fcRaw, "args") {
						c.walkAllJSONStrings(fcStart+fcf.ValStart, fcStart+fcf.ValEnd, depth+1)
					}
				}
			case f.KeyEqualFold(raw, "functionresponse"), f.KeyEqualFold(raw, "function_response"):
				frStart := start + f.ValStart
				frEnd := start + f.ValEnd
				frRaw := c.body[frStart:frEnd]
				if frRaw[0] != '{' || (c.usePrefilter && !scanRawBodyForSession(frRaw, c.sess)) {
					continue
				}
				var frBacking [8]wire.TopLevelField
				frFields, frOK := scanObjectFieldsInto(frRaw, frBacking[:])
				if !frOK || hasDuplicateExactFoldedKey(frRaw, frFields, "response") || hasDuplicateExactFoldedKey(frRaw, frFields, "parts") {
					c.fallbackDecodeMaskEncodeCanonical(frStart, frEnd, func(v any, sess *Session) (any, bool) {
						fr, ok := v.(map[string]any)
						if !ok {
							return v, false
						}
						changed := false
						if resp, ok := fr["response"]; ok {
							if nr, chg := maskJSONStrings(resp, sess); chg {
								fr["response"] = nr
								changed = true
							}
						}
						if parts, ok := fr["parts"]; ok {
							if np, chg := maskGeminiContent(parts, sess); chg {
								fr["parts"] = np
								changed = true
							}
						}
						return fr, changed
					})
					continue
				}
				for j := range frFields {
					frf := &frFields[j]
					switch {
					case frf.KeyEquals(frRaw, "response"):
						c.walkAllJSONStrings(frStart+frf.ValStart, frStart+frf.ValEnd, depth+1)
					case frf.KeyEquals(frRaw, "parts"):
						c.walkGeminiContent(frStart+frf.ValStart, frStart+frf.ValEnd, depth+1)
					}
				}
			}
		}
	}
}

func applyPIIByteEdits(body []byte, edits []piiByteEdit) []byte {
	newLen := len(body)
	if newLen > maxMaskPreallocBytes {
		newLen = maxMaskPreallocBytes
	}
	for _, e := range edits {
		span := e.end - e.start
		replLen := len(e.repl)
		if replLen >= span {
			delta := replLen - span
			if delta >= maxMaskPreallocBytes-newLen {
				newLen = maxMaskPreallocBytes
			} else {
				newLen += delta
			}
		} else {
			shrink := span - replLen
			if shrink >= newLen {
				newLen = 0
			} else {
				newLen -= shrink
			}
		}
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

func maskRequestBody(proto wire.Protocol, body []byte, sess *Session, usePrefilter bool) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	if usePrefilter && !scanRawBodyForSession(body, sess) {
		return body, false
	}
	var backing [32]wire.TopLevelField
	fields, ok := scanObjectFieldsInto(body, backing[:])
	if !ok {
		return body, false
	}

	ctx := rawMaskCtx{
		body:         body,
		sess:         sess,
		usePrefilter: usePrefilter,
	}
	defer ctx.clearScratch()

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
					wire.VisitArraySpans(valRaw, func(elStart, elEnd int) bool {
						ctx.walkAnthropicBlock(f.ValStart+elStart, f.ValStart+elEnd, 0)
						return true
					})
				case '"':
					ctx.maskRawString(f.ValStart, f.ValEnd)
				}
			case f.KeyEqualFold(body, "messages"):
				if valRaw[0] != '[' || (usePrefilter && !scanRawBodyForSession(valRaw, sess)) {
					continue
				}
				ctx.walkAnthropicMessagesArray(f.ValStart, f.ValEnd)
			}
		case wire.Chat:
			if f.KeyEqualFold(body, "messages") && valRaw[0] == '[' && (!usePrefilter || scanRawBodyForSession(valRaw, sess)) {
				wire.VisitArraySpans(valRaw, func(elStart, elEnd int) bool {
					ctx.walkChatMessage(f.ValStart+elStart, f.ValStart+elEnd)
					return true
				})
			}
		case wire.Responses:
			switch {
			case f.KeyEqualFold(body, "instructions"):
				if valRaw[0] == '"' && (!usePrefilter || scanRawBodyForSession(valRaw, sess)) {
					ctx.maskRawString(f.ValStart, f.ValEnd)
				}
			case f.KeyEqualFold(body, "input"):
				if usePrefilter && !scanRawBodyForSession(valRaw, sess) {
					continue
				}
				switch valRaw[0] {
				case '"':
					ctx.maskRawString(f.ValStart, f.ValEnd)
				case '{':
					ctx.walkResponsesInputItem(f.ValStart, f.ValEnd)
				case '[':
					wire.VisitArraySpans(valRaw, func(elStart, elEnd int) bool {
						ctx.walkResponsesInputItem(f.ValStart+elStart, f.ValStart+elEnd)
						return true
					})
				}
			}
		case wire.Gemini:
			if f.KeyEqualFold(body, "systeminstruction") || f.KeyEqualFold(body, "system_instruction") || f.KeyEqualFold(body, "contents") {
				if usePrefilter && !scanRawBodyForSession(valRaw, sess) {
					continue
				}
				ctx.walkGeminiContent(f.ValStart, f.ValEnd, 0)
			}
		}
	}
	if len(ctx.edits) == 0 {
		return body, false
	}
	return applyPIIByteEdits(body, ctx.edits), true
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
