package config

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// ChangeHandler is invoked whenever a valid reloaded configuration replaces the active one.
type ChangeHandler func(oldCfg, newCfg *Config)

// Manager holds the active Config safely across goroutines, supports live
// comment-preserving scalar persistence, and watches the file for external edits.
type Manager struct {
	path string

	writeMu  sync.Mutex
	mu       sync.RWMutex
	cfg      *Config
	handlers []ChangeHandler
}

// NewManager loads the initial configuration from path.
func NewManager(path string) (*Manager, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path %s: %w", path, err)
	}
	cfg, err := LoadConfig(absPath)
	if err != nil {
		return nil, err
	}
	return &Manager{
		path: absPath,
		cfg:  cfg,
	}, nil
}

// Path returns the absolute configuration file path managed by this Manager.
func (m *Manager) Path() string {
	return m.path
}

// Current returns the currently active Config snapshot.
func (m *Manager) Current() *Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// OnChange registers a callback invoked after successful reloads.
func (m *Manager) OnChange(fn ChangeHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers = append(m.handlers, fn)
}

// Reload re-reads and validates the config file, updating memory and notifying listeners.
func (m *Manager) Reload() (*Config, error) {
	nextCfg, err := LoadConfig(m.path)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	prevCfg := m.cfg
	m.cfg = nextCfg
	handlers := append([]ChangeHandler(nil), m.handlers...)
	m.mu.Unlock()

	for _, h := range handlers {
		h(prevCfg, nextCfg)
	}
	return nextCfg, nil
}

// SetScalar persists a scalar key to disk (preserving comments and ${ENV} refs)
// and reloads the active configuration immediately. Serialized via writeMu so
// concurrent Control API toggles cannot clobber each other's edits.
func (m *Manager) SetScalar(dotKey string, value any) (*Config, error) {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	if err := UpdateScalar(m.path, dotKey, value); err != nil {
		return nil, err
	}
	return m.Reload()
}

// Watch monitors the configuration file's parent directory via fsnotify to handle
// both in-place writes and atomic rename saves. Blocks until ctx is cancelled.
func (m *Manager) Watch(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create fsnotify watcher: %w", err)
	}
	defer watcher.Close()

	dir := filepath.Dir(m.path)
	base := filepath.Base(m.path)
	if err := watcher.Add(dir); err != nil {
		return fmt.Errorf("watch config dir %s: %w", dir, err)
	}

	const debounce = 100 * time.Millisecond
	var timer *time.Timer
	var timerCh <-chan time.Time

	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(debounce)
			timerCh = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(debounce)
	}

	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil
		case event, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if filepath.Base(event.Name) != base {
				continue
			}
			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Rename) {
				resetTimer()
			}
		case <-timerCh:
			timerCh = nil
			timer = nil
			if _, err := m.Reload(); err != nil {
				log.Printf("[config] ignored reload error for %s: %v", m.path, err)
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			log.Printf("[config] fsnotify error: %v", err)
		}
	}
}
