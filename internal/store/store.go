package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jryannel/json-server-go/internal/config"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
	ErrBadResource   = errors.New("unknown resource")
	ErrNotCollection = errors.New("resource is not a collection")
)

// Record is an arbitrary JSON object stored in a collection.
// Identity is the "id" key; values may be string or number after JSON decoding.
type Record = map[string]any

// Store wraps a JSON file. Collections (arrays of objects) are keyed by top-level
// name; singleton resources (object/scalar) are also supported and returned as-is.
type Store struct {
	cfg config.StoreConfig
	log *slog.Logger

	mu   sync.RWMutex
	data map[string]any // top-level: collection ([]Record) or singleton (any)
	seed []byte         // snapshot of initial file for Reset()

	// persistence
	dirty   bool
	timer   *time.Timer
	closeCh chan struct{}
}

func Open(cfg config.StoreConfig, log *slog.Logger) (*Store, error) {
	s := &Store{
		cfg:     cfg,
		log:     log,
		closeCh: make(chan struct{}),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) load() error {
	path := s.cfg.File
	if path == "" {
		return fmt.Errorf("store: file path is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			s.log.Warn("db file does not exist; starting empty", "file", path)
			s.data = map[string]any{}
			s.seed, _ = json.Marshal(s.data)
			return nil
		}
		return fmt.Errorf("read db: %w", err)
	}
	if len(raw) == 0 {
		s.data = map[string]any{}
		s.seed = []byte("{}")
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("parse db json: %w", err)
	}
	// Normalize: ensure every record in arrays has an "id" field.
	for k, v := range m {
		if arr, ok := v.([]any); ok {
			for i := range arr {
				if rec, ok := arr[i].(map[string]any); ok {
					if _, has := rec["id"]; !has {
						rec["id"] = s.nextID(arr, i)
					}
				}
			}
			m[k] = arr
		}
	}
	s.data = m
	s.seed = append([]byte(nil), raw...)
	return nil
}

// Close flushes pending writes.
func (s *Store) Close() error {
	close(s.closeCh)
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	dirty := s.dirty
	s.mu.Unlock()
	if dirty {
		return s.persistNow()
	}
	return nil
}

// Resources lists the top-level keys.
func (s *Store) Resources() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.data))
	for k := range s.data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// IsCollection reports whether the resource is an array collection.
func (s *Store) IsCollection(resource string) (bool, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[resource]
	if !ok {
		return false, false
	}
	_, isArr := v.([]any)
	return isArr, true
}

// Singleton returns the value of a non-collection resource.
func (s *Store) Singleton(resource string) (any, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[resource]
	if !ok {
		return nil, ErrBadResource
	}
	if _, isArr := v.([]any); isArr {
		return nil, fmt.Errorf("%w: %s is a collection", ErrNotCollection, resource)
	}
	return v, nil
}

// ListQuery describes filter/sort/page parameters for List.
type ListQuery struct {
	Filters map[string]string // field equality (string compare)
	Q       string            // full-text substring across string fields
	Sort    []string          // sort fields (may be comma-separated upstream)
	Order   []string          // "asc"/"desc" parallel to Sort
	Page    int               // 1-indexed; 0 = no pagination
	Limit   int               // page size; 0 = no limit
	Start   int               // alternative to page: 0-indexed start
	End     int               // exclusive end (0 = unset)
}

type ListResult struct {
	Items []Record
	Total int
	Page  int
	Limit int
}

// List returns a filtered/sorted/paged view over a collection.
func (s *Store) List(resource string, q ListQuery) (*ListResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	arr, err := s.collection(resource)
	if err != nil {
		return nil, err
	}
	items := make([]Record, 0, len(arr))
	for _, v := range arr {
		if r, ok := v.(map[string]any); ok {
			items = append(items, r)
		}
	}
	items = applyFilters(items, q.Filters, q.Q)
	total := len(items)
	if len(q.Sort) > 0 {
		applySort(items, q.Sort, q.Order)
	}
	items = applyPaging(items, q)
	return &ListResult{Items: items, Total: total, Page: q.Page, Limit: q.Limit}, nil
}

// Get returns a single record by id.
func (s *Store) Get(resource, id string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	arr, err := s.collection(resource)
	if err != nil {
		return nil, err
	}
	for _, v := range arr {
		if r, ok := v.(map[string]any); ok && idEquals(r["id"], id) {
			return r, nil
		}
	}
	return nil, ErrNotFound
}

// Create appends a new record. If "id" missing, one is generated.
func (s *Store) Create(resource string, rec Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[resource]
	if !ok {
		// auto-create empty collection if it doesn't exist
		v = []any{}
		s.data[resource] = v
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotCollection, resource)
	}
	if rec == nil {
		rec = Record{}
	}
	if _, has := rec["id"]; !has {
		rec["id"] = s.nextID(arr, len(arr))
	} else {
		for _, ex := range arr {
			if r, ok := ex.(map[string]any); ok && idEquals(r["id"], fmt.Sprint(rec["id"])) {
				return nil, ErrConflict
			}
		}
	}
	arr = append(arr, rec)
	s.data[resource] = arr
	s.markDirty()
	return rec, nil
}

// Replace overwrites the whole record (PUT semantics). Keeps id.
func (s *Store) Replace(resource, id string, rec Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	arr, err := s.collection(resource)
	if err != nil {
		return nil, err
	}
	for i, v := range arr {
		if r, ok := v.(map[string]any); ok && idEquals(r["id"], id) {
			if rec == nil {
				rec = Record{}
			}
			rec["id"] = r["id"]
			arr[i] = rec
			s.data[resource] = arr
			s.markDirty()
			return rec, nil
		}
	}
	return nil, ErrNotFound
}

// Patch merges fields into the existing record.
func (s *Store) Patch(resource, id string, patch Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	arr, err := s.collection(resource)
	if err != nil {
		return nil, err
	}
	for _, v := range arr {
		if r, ok := v.(map[string]any); ok && idEquals(r["id"], id) {
			for k, val := range patch {
				if k == "id" {
					continue
				}
				r[k] = val
			}
			s.markDirty()
			return r, nil
		}
	}
	return nil, ErrNotFound
}

// Delete removes a record by id.
func (s *Store) Delete(resource, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	arr, err := s.collection(resource)
	if err != nil {
		return err
	}
	for i, v := range arr {
		if r, ok := v.(map[string]any); ok && idEquals(r["id"], id) {
			arr = append(arr[:i], arr[i+1:]...)
			s.data[resource] = arr
			s.markDirty()
			return nil
		}
	}
	return ErrNotFound
}

// Snapshot returns a deep-copied JSON representation of the store.
func (s *Store) Snapshot() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return json.MarshalIndent(s.data, "", "  ")
}

// Reset restores the store from the seed bytes captured at load.
func (s *Store) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m map[string]any
	if len(s.seed) > 0 {
		if err := json.Unmarshal(s.seed, &m); err != nil {
			return fmt.Errorf("reset: parse seed: %w", err)
		}
	} else {
		m = map[string]any{}
	}
	s.data = m
	s.markDirty()
	return nil
}

// ---- internal helpers ----

func (s *Store) collection(resource string) ([]any, error) {
	v, ok := s.data[resource]
	if !ok {
		return nil, ErrBadResource
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotCollection, resource)
	}
	return arr, nil
}

// nextID returns a new id for a collection. For "int" strategy it scans existing
// ids and returns max+1; for "uuid" it generates a random hex id.
func (s *Store) nextID(arr []any, _ int) any {
	if s.cfg.IDStrategy == "uuid" {
		return randomHexID()
	}
	max := 0
	for _, v := range arr {
		if r, ok := v.(map[string]any); ok {
			switch x := r["id"].(type) {
			case float64:
				if int(x) > max {
					max = int(x)
				}
			case int:
				if x > max {
					max = x
				}
			case string:
				if n, err := strconv.Atoi(x); err == nil && n > max {
					max = n
				}
			}
		}
	}
	return float64(max + 1)
}

func randomHexID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

// idEquals compares an arbitrary id value to a string from a URL path.
func idEquals(idVal any, want string) bool {
	switch v := idVal.(type) {
	case string:
		return v == want
	case float64:
		// stored as JSON number — match either "1" or "1.0"
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10) == want
		}
		return strconv.FormatFloat(v, 'f', -1, 64) == want
	case int:
		return strconv.Itoa(v) == want
	case int64:
		return strconv.FormatInt(v, 10) == want
	case bool:
		return strconv.FormatBool(v) == want
	default:
		return fmt.Sprint(v) == want
	}
}

func applyFilters(items []Record, filters map[string]string, q string) []Record {
	if len(filters) == 0 && q == "" {
		return items
	}
	out := items[:0]
outer:
	for _, r := range items {
		for k, v := range filters {
			if !fieldEquals(r[k], v) {
				continue outer
			}
		}
		if q != "" && !fullTextMatch(r, q) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func fieldEquals(val any, want string) bool {
	if val == nil {
		return want == "" || want == "null"
	}
	switch v := val.(type) {
	case string:
		return v == want
	case bool:
		return strconv.FormatBool(v) == want
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10) == want
		}
		return strconv.FormatFloat(v, 'f', -1, 64) == want
	default:
		return fmt.Sprint(v) == want
	}
}

func fullTextMatch(r Record, q string) bool {
	q = strings.ToLower(q)
	for _, v := range r {
		if s, ok := v.(string); ok {
			if strings.Contains(strings.ToLower(s), q) {
				return true
			}
		}
	}
	return false
}

func applySort(items []Record, fields, orders []string) {
	sort.SliceStable(items, func(i, j int) bool {
		for idx, f := range fields {
			desc := false
			if idx < len(orders) && strings.EqualFold(orders[idx], "desc") {
				desc = true
			}
			cmp := compareValues(items[i][f], items[j][f])
			if cmp == 0 {
				continue
			}
			if desc {
				return cmp > 0
			}
			return cmp < 0
		}
		return false
	})
}

func compareValues(a, b any) int {
	switch av := a.(type) {
	case float64:
		if bv, ok := b.(float64); ok {
			switch {
			case av < bv:
				return -1
			case av > bv:
				return 1
			default:
				return 0
			}
		}
	case string:
		if bv, ok := b.(string); ok {
			return strings.Compare(av, bv)
		}
	case bool:
		if bv, ok := b.(bool); ok {
			if av == bv {
				return 0
			}
			if !av {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func applyPaging(items []Record, q ListQuery) []Record {
	n := len(items)
	if q.Start > 0 || q.End > 0 {
		start := q.Start
		end := q.End
		if end <= 0 || end > n {
			end = n
		}
		if start < 0 {
			start = 0
		}
		if start > end {
			start = end
		}
		return items[start:end]
	}
	if q.Limit > 0 {
		page := q.Page
		if page <= 0 {
			page = 1
		}
		start := (page - 1) * q.Limit
		if start >= n {
			return []Record{}
		}
		end := start + q.Limit
		if end > n {
			end = n
		}
		return items[start:end]
	}
	return items
}

// ---- persistence ----

func (s *Store) markDirty() {
	if s.cfg.PersistMode == "off" {
		return
	}
	s.dirty = true
	if s.cfg.PersistMode == "immediate" {
		// Hold the lock — caller already holds s.mu. Persist while locked.
		if err := s.persistLocked(); err != nil {
			s.log.Error("persist failed", "err", err)
		}
		return
	}
	// debounced (default)
	window := s.cfg.DebounceWindow
	if window <= 0 {
		window = 500 * time.Millisecond
	}
	if s.timer != nil {
		s.timer.Reset(window)
		return
	}
	s.timer = time.AfterFunc(window, func() {
		if err := s.persistNow(); err != nil {
			s.log.Error("persist failed", "err", err)
		}
	})
}

func (s *Store) persistNow() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked()
}

func (s *Store) persistLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal db: %w", err)
	}
	path := s.cfg.File
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fmt.Errorf("write tmp db: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename db: %w", err)
	}
	s.dirty = false
	s.timer = nil
	return nil
}
