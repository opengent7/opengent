package relay

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
)

var (
	errBadHello    = errors.New("bad ClientHello")
	errSNIMismatch = errors.New("SNI does not match server_name")

	errHelloTooLarge    = errors.New("ClientHello exceeds the size limit")
	errBadHelloTooLarge = fmt.Errorf("%w: %w", errBadHello, errHelloTooLarge)
)

const (
	defaultHelloPoolCap = 16 * 1024
	maxPooledHelloCap   = 64 * 1024
	tlsRecordHeaderLen  = 5
	tlsHandshakeHeader  = 4
	tlsRecordHandshake  = 0x16
	tlsHandshakeClient  = 0x01
	tlsMaxPlaintext     = 16384

	extServerName           uint16 = 0x0000
	extStatusRequest        uint16 = 0x0005
	extSupportedGroups      uint16 = 0x000a
	extSupportedPoints      uint16 = 0x000b
	extSignatureAlgorithms  uint16 = 0x000d
	extALPN                 uint16 = 0x0010
	extSCT                  uint16 = 0x0012
	extExtendedMasterSecret uint16 = 0x0017
	extPreSharedKey         uint16 = 0x0029
	extEarlyData            uint16 = 0x002a
	extSupportedVers        uint16 = 0x002b
	extCookie               uint16 = 0x002c
	extPSKModes             uint16 = 0x002d
	extSignatureAlgsCert    uint16 = 0x0032
	extKeyShare             uint16 = 0x0033
	extEncryptedClientHello uint16 = 0xfe0d
	extRenegotiationInfo    uint16 = 0xff01
)

type helloInfo struct {
	sni      []byte
	hasTLS13 bool
	hasH2    bool
}

type helloBuf struct {
	raw  []byte
	frag []byte
	n    int
}

var helloBufPool = sync.Pool{
	New: func() any {
		return &helloBuf{raw: make([]byte, defaultHelloPoolCap)}
	},
}

func acquireHelloBuf(maxBytes int) *helloBuf {
	b := helloBufPool.Get().(*helloBuf)
	if cap(b.raw) < maxBytes {
		b.raw = make([]byte, maxBytes)
	} else {
		b.raw = b.raw[:maxBytes]
	}
	b.frag = b.frag[:0]
	b.n = 0
	return b
}

func (b *helloBuf) bytes() []byte {
	if b == nil {
		return nil
	}
	return b.raw[:b.n]
}

func (b *helloBuf) release() {
	if b == nil {
		return
	}
	if cap(b.raw) > maxPooledHelloCap || cap(b.frag) > maxPooledHelloCap {
		return
	}
	b.n = 0
	b.frag = b.frag[:0]
	helloBufPool.Put(b)
}

func readClientHello(conn net.Conn, maxBytes int) (*helloInfo, []byte, error) {
	info, buf, err := readClientHelloPooled(conn, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	raw := bytes.Clone(buf.bytes())
	sniCopy := bytes.Clone(info.sni)
	buf.release()
	info.sni = sniCopy
	return &info, raw, nil
}

func readClientHelloPooled(conn net.Conn, maxBytes int) (helloInfo, *helloBuf, error) {
	if maxBytes <= 0 {
		return helloInfo{}, nil, errBadHelloTooLarge
	}
	b := acquireHelloBuf(maxBytes)

	var (
		recordOff    int
		msgLen       = -1
		hsTotal      int
		firstPayload []byte
		multiRecord  bool
	)

	for {
		hdrEnd := recordOff + tlsRecordHeaderLen
		if hdrEnd > maxBytes {
			b.release()
			return helloInfo{}, nil, errBadHelloTooLarge
		}
		for b.n < hdrEnd {
			n, err := conn.Read(b.raw[b.n:maxBytes])
			b.n += n
			if b.n >= hdrEnd {
				break
			}
			if err != nil {
				b.release()
				return helloInfo{}, nil, errors.Join(errBadHello, err)
			}
		}

		hdr := b.raw[recordOff:hdrEnd]
		typ := hdr[0]
		recVer := uint16(hdr[1])<<8 | uint16(hdr[2])
		recLen := int(hdr[3])<<8 | int(hdr[4])
		if typ != tlsRecordHandshake || recVer >= 0x1000 {
			b.release()
			return helloInfo{}, nil, errBadHello
		}
		if recLen == 0 || recLen > tlsMaxPlaintext {
			b.release()
			return helloInfo{}, nil, errBadHello
		}
		recordEnd := hdrEnd + recLen
		if recordEnd > maxBytes {
			b.release()
			return helloInfo{}, nil, errBadHelloTooLarge
		}
		for b.n < recordEnd {
			n, err := conn.Read(b.raw[b.n:maxBytes])
			b.n += n
			if b.n >= recordEnd {
				break
			}
			if err != nil {
				b.release()
				return helloInfo{}, nil, errors.Join(errBadHello, err)
			}
		}

		payload := b.raw[hdrEnd:recordEnd]
		recordOff = recordEnd
		if hsTotal == 0 {
			firstPayload = payload
			hsTotal = len(payload)
		} else {
			if !multiRecord {
				multiRecord = true
				b.frag = append(b.frag[:0], firstPayload...)
			}
			b.frag = append(b.frag, payload...)
			hsTotal += len(payload)
		}

		if msgLen < 0 && hsTotal >= tlsHandshakeHeader {
			hs := firstPayload
			if multiRecord {
				hs = b.frag
			}
			if hs[0] != tlsHandshakeClient {
				b.release()
				return helloInfo{}, nil, errBadHello
			}
			bodyLen := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
			msgLen = tlsHandshakeHeader + bodyLen
			if msgLen > maxBytes {
				b.release()
				return helloInfo{}, nil, errBadHelloTooLarge
			}
		}

		if msgLen >= 0 && hsTotal >= msgLen {
			hs := firstPayload
			if multiRecord {
				hs = b.frag
			}
			info, ok := parseClientHelloMessage(hs[:msgLen])
			if !ok {
				b.release()
				return helloInfo{}, nil, errBadHello
			}
			return info, b, nil
		}
	}
}

func parseClientHelloMessage(data []byte) (helloInfo, bool) {
	if len(data) < tlsHandshakeHeader+2+32+1 {
		return helloInfo{}, false
	}
	pos := tlsHandshakeHeader + 2 + 32

	sessionIDLen := int(data[pos])
	pos++
	if pos+sessionIDLen+2 > len(data) {
		return helloInfo{}, false
	}
	pos += sessionIDLen

	csLen := int(data[pos])<<8 | int(data[pos+1])
	pos += 2
	if csLen%2 != 0 || pos+csLen+1 > len(data) {
		return helloInfo{}, false
	}
	pos += csLen

	compLen := int(data[pos])
	pos++
	if pos+compLen > len(data) {
		return helloInfo{}, false
	}
	pos += compLen

	if pos == len(data) {
		return helloInfo{}, true
	}
	if pos+2 > len(data) {
		return helloInfo{}, false
	}
	extTotalLen := int(data[pos])<<8 | int(data[pos+1])
	pos += 2
	if pos+extTotalLen != len(data) {
		return helloInfo{}, false
	}

	var (
		info      helloInfo
		seenStack [64]uint16
		seenCount int
		seenMap   map[uint16]struct{}
	)

	for pos < len(data) {
		if pos+4 > len(data) {
			return helloInfo{}, false
		}
		extType := uint16(data[pos])<<8 | uint16(data[pos+1])
		extLen := int(data[pos+2])<<8 | int(data[pos+3])
		pos += 4
		if pos+extLen > len(data) {
			return helloInfo{}, false
		}
		extData := data[pos : pos+extLen]
		pos += extLen

		if seenMap != nil {
			if _, dup := seenMap[extType]; dup {
				return helloInfo{}, false
			}
			seenMap[extType] = struct{}{}
		} else {
			for i := range seenCount {
				if seenStack[i] == extType {
					return helloInfo{}, false
				}
			}
			if seenCount < len(seenStack) {
				seenStack[seenCount] = extType
				seenCount++
			} else {
				seenMap = make(map[uint16]struct{}, len(seenStack)+8)
				for _, id := range seenStack {
					seenMap[id] = struct{}{}
				}
				seenMap[extType] = struct{}{}
			}
		}

		switch extType {
		case extServerName:
			if len(extData) < 2 {
				return helloInfo{}, false
			}
			listLen := int(extData[0])<<8 | int(extData[1])
			if listLen == 0 || 2+listLen != len(extData) {
				return helloInfo{}, false
			}
			ep := 2
			for ep < len(extData) {
				if ep+3 > len(extData) {
					return helloInfo{}, false
				}
				nameType := extData[ep]
				nameLen := int(extData[ep+1])<<8 | int(extData[ep+2])
				ep += 3
				if nameLen == 0 || ep+nameLen > len(extData) {
					return helloInfo{}, false
				}
				name := extData[ep : ep+nameLen]
				ep += nameLen
				if nameType != 0 {
					continue
				}
				if len(info.sni) != 0 || name[len(name)-1] == '.' {
					return helloInfo{}, false
				}
				info.sni = name
			}

		case extALPN:
			if len(extData) < 2 {
				return helloInfo{}, false
			}
			listLen := int(extData[0])<<8 | int(extData[1])
			if listLen == 0 || 2+listLen != len(extData) {
				return helloInfo{}, false
			}
			ep := 2
			for ep < len(extData) {
				protoLen := int(extData[ep])
				ep++
				if protoLen == 0 || ep+protoLen > len(extData) {
					return helloInfo{}, false
				}
				proto := extData[ep : ep+protoLen]
				ep += protoLen
				if protoLen == 2 && proto[0] == 'h' && proto[1] == '2' {
					info.hasH2 = true
				}
			}

		case extSupportedVers:
			if len(extData) < 1 {
				return helloInfo{}, false
			}
			listLen := int(extData[0])
			if listLen == 0 || listLen%2 != 0 || 1+listLen != len(extData) {
				return helloInfo{}, false
			}
			for ep := 1; ep < len(extData); ep += 2 {
				v := uint16(extData[ep])<<8 | uint16(extData[ep+1])
				if v == tls.VersionTLS13 {
					info.hasTLS13 = true
				}
			}

		case extStatusRequest:
			if !validStatusRequestExt(extData) {
				return helloInfo{}, false
			}

		case extSupportedGroups, extSignatureAlgorithms, extSignatureAlgsCert:
			if !validUint16ListExt(extData) {
				return helloInfo{}, false
			}

		case extSupportedPoints:
			if len(extData) < 1 {
				return helloInfo{}, false
			}
			listLen := int(extData[0])
			if listLen == 0 || 1+listLen != len(extData) {
				return helloInfo{}, false
			}

		case extSCT, extExtendedMasterSecret, extEarlyData:
			if len(extData) != 0 {
				return helloInfo{}, false
			}

		case extCookie:
			if len(extData) < 2 {
				return helloInfo{}, false
			}
			cookieLen := int(extData[0])<<8 | int(extData[1])
			if cookieLen == 0 || 2+cookieLen != len(extData) {
				return helloInfo{}, false
			}

		case extPSKModes, extRenegotiationInfo:
			if len(extData) < 1 || 1+int(extData[0]) != len(extData) {
				return helloInfo{}, false
			}

		case extKeyShare:
			if !validKeyShareExt(extData) {
				return helloInfo{}, false
			}

		case extEncryptedClientHello:
			if !validECHExt(extData) {
				return helloInfo{}, false
			}

		case extPreSharedKey:
			if pos != len(data) || !validPreSharedKeyExt(extData) {
				return helloInfo{}, false
			}
		}
	}

	return info, true
}

func validUint16ListExt(extData []byte) bool {
	if len(extData) < 2 {
		return false
	}
	listLen := int(extData[0])<<8 | int(extData[1])
	return listLen > 0 && listLen%2 == 0 && 2+listLen == len(extData)
}

func validStatusRequestExt(extData []byte) bool {
	if len(extData) < 5 {
		return false
	}
	ep := 1
	respLen := int(extData[ep])<<8 | int(extData[ep+1])
	ep += 2
	if ep+respLen+2 > len(extData) {
		return false
	}
	ep += respLen
	reqLen := int(extData[ep])<<8 | int(extData[ep+1])
	ep += 2
	return ep+reqLen == len(extData)
}

func validKeyShareExt(extData []byte) bool {
	if len(extData) < 2 {
		return false
	}
	sharesLen := int(extData[0])<<8 | int(extData[1])
	if 2+sharesLen != len(extData) {
		return false
	}
	ep := 2
	for ep < len(extData) {
		if ep+4 > len(extData) {
			return false
		}
		keyLen := int(extData[ep+2])<<8 | int(extData[ep+3])
		ep += 4
		if keyLen == 0 || ep+keyLen > len(extData) {
			return false
		}
		ep += keyLen
	}
	return true
}

func validECHExt(extData []byte) bool {
	if len(extData) == 0 {
		return true
	}
	switch extData[0] {
	case 1:
		return len(extData) == 1
	case 0:
		if len(extData) < 8 {
			return false
		}
		ep := 6
		encapLen := int(extData[ep])<<8 | int(extData[ep+1])
		ep += 2
		if ep+encapLen+2 > len(extData) {
			return false
		}
		ep += encapLen
		payloadLen := int(extData[ep])<<8 | int(extData[ep+1])
		ep += 2
		return ep+payloadLen <= len(extData)
	default:
		return false
	}
}

func validPreSharedKeyExt(extData []byte) bool {
	if len(extData) < 2 {
		return false
	}
	identitiesLen := int(extData[0])<<8 | int(extData[1])
	ep := 2
	identitiesEnd := ep + identitiesLen
	if identitiesLen == 0 || identitiesEnd > len(extData) {
		return false
	}
	for ep < identitiesEnd {
		if ep+2 > identitiesEnd {
			return false
		}
		labelLen := int(extData[ep])<<8 | int(extData[ep+1])
		ep += 2
		if labelLen == 0 || ep+labelLen+4 > identitiesEnd {
			return false
		}
		ep += labelLen + 4
	}
	if ep+2 > len(extData) {
		return false
	}
	bindersLen := int(extData[ep])<<8 | int(extData[ep+1])
	ep += 2
	if bindersLen == 0 || ep+bindersLen != len(extData) {
		return false
	}
	for ep < len(extData) {
		binderLen := int(extData[ep])
		ep++
		if binderLen == 0 || ep+binderLen > len(extData) {
			return false
		}
		ep += binderLen
	}
	return true
}

func (h *helloInfo) check(serverName string, requireH2 bool) error {
	if !equalFoldHostname(h.sni, serverName) {
		return errSNIMismatch
	}
	if !h.hasTLS13 {
		return errBadHello
	}
	if requireH2 && !h.hasH2 {
		return errBadHello
	}
	return nil
}

func equalFoldHostname(b []byte, target string) bool {
	if len(b) != len(target) {
		for _, c := range b {
			if c >= 0x80 {
				return strings.EqualFold(string(b), target)
			}
		}
		for i := range len(target) {
			if target[i] >= 0x80 {
				return strings.EqualFold(string(b), target)
			}
		}
		return false
	}
	for i := range len(b) {
		cb := b[i]
		ct := target[i]
		if cb >= 0x80 || ct >= 0x80 {
			return strings.EqualFold(string(b), target)
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ct >= 'A' && ct <= 'Z' {
			ct += 'a' - 'A'
		}
		if cb != ct {
			return false
		}
	}
	return true
}
