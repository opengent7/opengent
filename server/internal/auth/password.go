package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

type Argon2Params struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
	SaltLen   uint32
	KeyLen    uint32
}

var DefaultArgon2Params = Argon2Params{MemoryKiB: 64 * 1024, Time: 3, Threads: 4, SaltLen: 16, KeyLen: 32}

const (
	maxVerifyMemoryKiB uint32 = 256 * 1024
	maxVerifyTime      uint32 = 16
	maxVerifyThreads   uint8  = 16
	maxVerifySaltLen          = 1024
	maxVerifyKeyLen           = 1024
	maxDefaultWorkers         = 4
)

var (
	errMalformedHash  = errors.New("malformed password hash")
	argon2VersionPart = "v=" + strconv.Itoa(argon2.Version)
)

type parsedArgon2Hash struct {
	memoryKiB uint32
	time      uint32
	threads   uint8
	salt      []byte
	hash      []byte
	keyLen    uint32
}

type HasherOption func(*Hasher)

func WithMaxConcurrent(n int) HasherOption {
	return func(h *Hasher) {
		if n > 0 {
			h.maxConcurrent = n
		}
	}
}

type Hasher struct {
	params        Argon2Params
	dummy         string
	dummyRaw      string
	dummyParsed   parsedArgon2Hash
	hasDummy      bool
	maxConcurrent int
	semOnce       sync.Once
	sem           chan struct{}
}

func defaultMaxConcurrent() int {
	return max(1, min(runtime.GOMAXPROCS(0), maxDefaultWorkers))
}

func NewHasher(p Argon2Params, opts ...HasherOption) (*Hasher, error) {
	h := &Hasher{params: p}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	h.semaphore()
	dummy, err := h.Hash("opengent-dummy-password")
	if err != nil {
		return nil, fmt.Errorf("initialize password hasher: %w", err)
	}
	parsed, err := h.parseHash(dummy)
	if err != nil {
		return nil, fmt.Errorf("initialize password hasher: %w", err)
	}
	h.dummy = dummy
	h.dummyRaw = dummy
	h.dummyParsed = parsed
	h.hasDummy = true
	return h, nil
}

func (h *Hasher) semaphore() chan struct{} {
	h.semOnce.Do(func() {
		if h.sem != nil {
			return
		}
		n := h.maxConcurrent
		if n <= 0 {
			n = defaultMaxConcurrent()
		}
		h.sem = make(chan struct{}, n)
	})
	return h.sem
}

func (h *Hasher) acquire(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sem := h.semaphore()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-sem
		return nil, err
	}
	return func() { <-sem }, nil
}

func (h *Hasher) verifyLimits() (maxMem uint32, maxTime uint32, maxThreads uint8, maxSalt int, maxKey int) {
	maxMem = max(maxVerifyMemoryKiB, h.params.MemoryKiB)
	maxTime = max(maxVerifyTime, h.params.Time)
	maxThreads = max(maxVerifyThreads, h.params.Threads)
	maxSalt = max(maxVerifySaltLen, int(min(h.params.SaltLen, math.MaxInt32)))
	maxKey = max(maxVerifyKeyLen, int(min(h.params.KeyLen, math.MaxInt32)))
	return maxMem, maxTime, maxThreads, maxSalt, maxKey
}

func (h *Hasher) parseHash(encoded string) (parsedArgon2Hash, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != argon2VersionPart {
		return parsedArgon2Hash{}, errMalformedHash
	}
	mPart, rest, ok := strings.Cut(parts[3], ",")
	if !ok {
		return parsedArgon2Hash{}, errMalformedHash
	}
	tPart, pPart, ok := strings.Cut(rest, ",")
	if !ok || strings.ContainsRune(pPart, ',') {
		return parsedArgon2Hash{}, errMalformedHash
	}
	mStr, ok := strings.CutPrefix(mPart, "m=")
	if !ok {
		return parsedArgon2Hash{}, errMalformedHash
	}
	tStr, ok := strings.CutPrefix(tPart, "t=")
	if !ok {
		return parsedArgon2Hash{}, errMalformedHash
	}
	pStr, ok := strings.CutPrefix(pPart, "p=")
	if !ok {
		return parsedArgon2Hash{}, errMalformedHash
	}
	m64, err := strconv.ParseUint(mStr, 10, 32)
	if err != nil {
		return parsedArgon2Hash{}, errMalformedHash
	}
	t64, err := strconv.ParseUint(tStr, 10, 32)
	if err != nil {
		return parsedArgon2Hash{}, errMalformedHash
	}
	p64, err := strconv.ParseUint(pStr, 10, 8)
	if err != nil {
		return parsedArgon2Hash{}, errMalformedHash
	}
	mem := uint32(m64)
	timeCost := uint32(t64)
	threads := uint8(p64)
	maxMem, maxTime, maxThreads, maxSalt, maxKey := h.verifyLimits()
	if mem == 0 || mem > maxMem || timeCost == 0 || timeCost > maxTime || threads == 0 || threads > maxThreads {
		return parsedArgon2Hash{}, errMalformedHash
	}
	b64 := base64.RawStdEncoding
	if b64.DecodedLen(len(parts[4])) > maxSalt || b64.DecodedLen(len(parts[5])) > maxKey {
		return parsedArgon2Hash{}, errMalformedHash
	}
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) > maxSalt {
		return parsedArgon2Hash{}, errMalformedHash
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 || len(want) > maxKey || len(want) > math.MaxUint32 {
		return parsedArgon2Hash{}, errMalformedHash
	}
	return parsedArgon2Hash{
		memoryKiB: mem,
		time:      timeCost,
		threads:   threads,
		salt:      salt,
		hash:      want,
		keyLen:    uint32(len(want)), //nolint:gosec // len(want) is validated to be in [1, maxKey] where maxKey <= math.MaxInt32
	}, nil
}

func (h *Hasher) Hash(password string) (string, error) {
	return h.HashContext(context.Background(), password)
}

func (h *Hasher) HashContext(ctx context.Context, password string) (string, error) {
	if h.params.Time == 0 || h.params.Threads == 0 {
		return "", errors.New("argon2 time and threads must be positive")
	}
	if h.params.MemoryKiB == 0 || h.params.KeyLen == 0 {
		return "", errors.New("argon2 memory and key length must be positive")
	}
	release, err := h.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()

	salt := make([]byte, h.params.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	p := h.params
	key := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, p.KeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.MemoryKiB, p.Time, p.Threads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

func (h *Hasher) Verify(password, encoded string) (bool, error) {
	return h.VerifyContext(context.Background(), password, encoded)
}

func (h *Hasher) VerifyContext(ctx context.Context, password, encoded string) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	parsed, err := h.parseHash(encoded)
	if err != nil {
		return false, err
	}
	return h.verifyParsedContext(ctx, password, parsed)
}

func (h *Hasher) verifyParsedContext(ctx context.Context, password string, parsed parsedArgon2Hash) (bool, error) {
	release, err := h.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()

	got := argon2.IDKey([]byte(password), parsed.salt, parsed.time, parsed.memoryKiB, parsed.threads, parsed.keyLen)
	return subtle.ConstantTimeCompare(got, parsed.hash) == 1, nil
}

func (h *Hasher) VerifyDummy(password string) {
	_ = h.VerifyDummyContext(context.Background(), password)
}

func (h *Hasher) VerifyDummyContext(ctx context.Context, password string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if h.hasDummy && h.dummy == h.dummyRaw {
		_, err := h.verifyParsedContext(ctx, password, h.dummyParsed)
		return err
	}
	if h.dummy != "" {
		_, err := h.VerifyContext(ctx, password, h.dummy)
		return err
	}
	p := h.params
	if p.Time == 0 || p.Threads == 0 || p.MemoryKiB == 0 {
		p = DefaultArgon2Params
	}
	saltLen := p.SaltLen
	if saltLen == 0 {
		saltLen = DefaultArgon2Params.SaltLen
	}
	keyLen := p.KeyLen
	if keyLen == 0 {
		keyLen = DefaultArgon2Params.KeyLen
	}
	fallback := parsedArgon2Hash{
		memoryKiB: p.MemoryKiB,
		time:      p.Time,
		threads:   p.Threads,
		salt:      make([]byte, saltLen),
		hash:      make([]byte, keyLen),
		keyLen:    keyLen,
	}
	_, err := h.verifyParsedContext(ctx, password, fallback)
	return err
}
