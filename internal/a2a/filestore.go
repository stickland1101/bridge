package a2a

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrBadHash        = errors.New("a2a: invalid content hash")
	ErrObjectNotFound = errors.New("a2a: file store object not found")
	ErrInvalidTTL     = errors.New("a2a: signed URL TTL must be positive")
	ErrURLInvalid     = errors.New("a2a: invalid signed URL")
	ErrURLExpired     = errors.New("a2a: signed URL expired")
	ErrURLSignature   = errors.New("a2a: signed URL signature mismatch")
)

// FileStoreConfig configures a content-addressed FileStore.
type FileStoreConfig struct {
	// Root is the directory that holds objects. Required.
	Root string
	// SigningKey authenticates short-lived URLs. Required; use at least 32
	// random bytes and the same key on every control-plane process.
	SigningKey []byte
	// BaseURL is the public prefix of file URLs, e.g.
	// https://bridge.example/files. Defaults to https://bridge.invalid/files.
	BaseURL string
	// Now overrides the clock in tests.
	Now func() time.Time
}

// FileStore stores artifact bytes by sha256, independent of TaskStore. Files
// are never put into an LLM context directly; Summarize returns a bounded
// digest instead.
type FileStore struct {
	root    string
	key     []byte
	baseURL string
	now     func() time.Time
}

const (
	defaultFileStoreBase   = "https://bridge.invalid/files"
	DefaultSummaryInline   = 64 << 10
	DefaultSummaryHeadTail = 4 << 10
)

// NewFileStore opens (creating if needed) a content-addressed object store.
func NewFileStore(cfg FileStoreConfig) (*FileStore, error) {
	if strings.TrimSpace(cfg.Root) == "" {
		return nil, errors.New("a2a: FileStore requires a root directory")
	}
	if len(cfg.SigningKey) == 0 {
		return nil, errors.New("a2a: FileStore requires a signing key")
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = defaultFileStoreBase
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	key := append([]byte(nil), cfg.SigningKey...)
	return &FileStore{root: root, key: key, baseURL: base, now: now}, nil
}

// Root is the object directory.
func (s *FileStore) Root() string { return s.root }

func validContentHash(hash string) bool { return sha256Re.MatchString(hash) }

func (s *FileStore) objectPath(hash string) (string, error) {
	if !validContentHash(hash) {
		return "", fmt.Errorf("%w: %q", ErrBadHash, hash)
	}
	return filepath.Join(s.root, "objects", hash[:2], hash), nil
}

// Put stores data and returns its sha256. Storing identical content twice
// keeps a single object.
func (s *FileStore) Put(data []byte) (string, error) {
	hash, _, err := s.PutReader(bytes.NewReader(data))
	return hash, err
}

// PutReader streams r into the store and returns sha256 and size.
func (s *FileStore) PutReader(r io.Reader) (string, int64, error) {
	tmp, err := os.CreateTemp(s.root, ".put-*")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()

	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}
	hash := hex.EncodeToString(h.Sum(nil))
	dest, err := s.objectPath(hash)
	if err != nil {
		return "", 0, err
	}
	if _, err := os.Stat(dest); err == nil {
		return hash, size, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", 0, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return "", 0, err
	}
	return hash, size, nil
}

// PutFile stores a host file.
func (s *FileStore) PutFile(hostPath string) (string, int64, error) {
	f, err := os.Open(hostPath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return s.PutReader(f)
}

// Open opens an object for reading.
func (s *FileStore) Open(hash string) (*os.File, error) {
	p, err := s.objectPath(hash)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrObjectNotFound, hash)
	}
	return f, err
}

// Read returns a whole object. Callers must not use this for unbounded
// artifacts; use Summarize for anything destined for a model context.
func (s *FileStore) Read(hash string) ([]byte, error) {
	f, err := s.Open(hash)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Stat reports object metadata.
func (s *FileStore) Stat(hash string) (os.FileInfo, error) {
	p, err := s.objectPath(hash)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrObjectNotFound, hash)
	}
	return info, err
}

// Has reports whether the object is present.
func (s *FileStore) Has(hash string) bool {
	_, err := s.Stat(hash)
	return err == nil
}

// FileSummary is a bounded description of a stored file.
type FileSummary struct {
	Hash      string
	Size      int64
	Truncated bool
	Binary    bool
	Text      string
	Note      string
}

// Summarize produces a bounded representation of an object for a model
// context. Objects at or below maxInline (default DefaultSummaryInline) are
// returned in full when they are text. Larger objects return head and tail
// only, with the omitted byte count; binary objects never include bytes.
func (s *FileStore) Summarize(hash string, maxInline int64) (FileSummary, error) {
	f, err := s.Open(hash)
	if err != nil {
		return FileSummary{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return FileSummary{}, err
	}
	size := info.Size()
	if maxInline <= 0 {
		maxInline = DefaultSummaryInline
	}
	if size <= maxInline {
		data, err := io.ReadAll(io.LimitReader(f, maxInline))
		if err != nil {
			return FileSummary{}, err
		}
		sum := FileSummary{Hash: hash, Size: size}
		if looksBinary(data) {
			sum.Binary = true
			sum.Note = "binary object; content not included in model context"
			return sum, nil
		}
		sum.Text = string(data)
		return sum, nil
	}

	headLen := int64(DefaultSummaryHeadTail)
	tailLen := int64(DefaultSummaryHeadTail)
	if size <= headLen+tailLen {
		data, err := io.ReadAll(io.LimitReader(f, headLen+tailLen))
		if err != nil {
			return FileSummary{}, err
		}
		if looksBinary(data) {
			return FileSummary{Hash: hash, Size: size, Binary: true,
				Note: "binary object; content not included in model context"}, nil
		}
		return FileSummary{Hash: hash, Size: size, Text: string(data)}, nil
	}
	head := make([]byte, headLen)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return FileSummary{}, err
	}
	head = head[:n]
	if looksBinary(head) {
		return FileSummary{Hash: hash, Size: size, Truncated: true, Binary: true,
			Note: "binary object; content not included in model context"}, nil
	}
	tail := make([]byte, tailLen)
	if _, err := f.Seek(-tailLen, io.SeekEnd); err != nil {
		return FileSummary{}, err
	}
	n, err = io.ReadFull(f, tail)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return FileSummary{}, err
	}
	tail = tail[:n]
	omitted := size - int64(len(head)) - int64(len(tail))
	if omitted < 0 {
		omitted = 0
	}
	text := fmt.Sprintf("%s\n…[%d bytes omitted]…\n%s", head, omitted, tail)
	return FileSummary{
		Hash:      hash,
		Size:      size,
		Truncated: true,
		Text:      text,
		Note:      "object exceeds inline limit; fetch bytes through the signed URL, not the model context",
	}, nil
}

func looksBinary(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

func (s *FileStore) sign(hash string, expires int64) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(hash))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(strconv.FormatInt(expires, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// SignedURL returns a short-lived URL for an object. The signature binds the
// content hash and expiry; VerifyURL rejects tampering and expiry.
func (s *FileStore) SignedURL(hash string, ttl time.Duration) (string, error) {
	if !validContentHash(hash) {
		return "", fmt.Errorf("%w: %q", ErrBadHash, hash)
	}
	if ttl <= 0 {
		return "", ErrInvalidTTL
	}
	expires := s.now().Add(ttl).Unix()
	return fmt.Sprintf("%s/%s?expires=%d&sig=%s", s.baseURL, hash, expires, s.sign(hash, expires)), nil
}

// VerifyURL validates a signed URL and returns its content hash. It is the
// server-side check a FileStore HTTP handler must perform before serving bytes.
func (s *FileStore) VerifyURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("%w: %v", ErrURLInvalid, err)
	}
	hash := strings.TrimPrefix(u.Path, "/")
	if i := strings.LastIndex(hash, "/"); i >= 0 {
		hash = hash[i+1:]
	}
	if !validContentHash(hash) {
		return "", fmt.Errorf("%w: path is not a content hash", ErrURLInvalid)
	}
	q := u.Query()
	expiresRaw := q.Get("expires")
	sig := q.Get("sig")
	if expiresRaw == "" || sig == "" {
		return "", fmt.Errorf("%w: missing expires or sig", ErrURLInvalid)
	}
	expires, err := strconv.ParseInt(expiresRaw, 10, 64)
	if err != nil {
		return "", fmt.Errorf("%w: bad expires", ErrURLInvalid)
	}
	if !s.now().Before(time.Unix(expires, 0)) {
		return "", fmt.Errorf("%w: %s", ErrURLExpired, hash)
	}
	if !hmac.Equal([]byte(sig), []byte(s.sign(hash, expires))) {
		return "", fmt.Errorf("%w: %s", ErrURLSignature, hash)
	}
	return hash, nil
}
