package sysinfo

import (
	"sync"
	"sync/atomic"
	"time"
)

// Collector runs a background goroutine that periodically collects system stats
// and caches them for consumption by all tmux sessions.
type Collector struct {
	mu        sync.RWMutex
	stats     Stats
	interval  time.Duration
	stopCh    chan struct{}
	readyCh   chan struct{}
	readyOnce sync.Once
	started   atomic.Bool
	onUpdate  func() // called after each collection cycle
}

// NewCollector creates a new stats collector. Call Start() to begin collection.
// onUpdate is called after each collection cycle (e.g., to refresh tmux status bars).
func NewCollector(intervalSeconds int, onUpdate func()) *Collector {
	if intervalSeconds <= 0 {
		intervalSeconds = 5
	}
	return &Collector{
		interval: time.Duration(intervalSeconds) * time.Second,
		stopCh:   make(chan struct{}),
		readyCh:  make(chan struct{}),
		onUpdate: onUpdate,
	}
}

// Start begins the background collection goroutine.
//
// Everything — the one-time GPU probe and the initial collection — runs inside
// the goroutine. Start() must never block its caller: it runs on the UI's
// critical path (Home.Init, before the first paint), and a slow stat source
// (e.g. a wedged `netstat -ib` on macOS) would otherwise freeze the TUI on a
// blank screen until it returned.
func (c *Collector) Start() {
	c.started.Store(true)
	go func() {
		// Publish fast local stats (CPU, Memory, Disk, Load) immediately so
		// startup renders do not wait behind slow external probes (nvidia-smi,
		// netstat -ib) and the header already has host stats on the first frame.
		initial := Stats{
			CPU:    collectCPU(),
			Memory: collectMemory(),
			Disk:   collectDisk(),
			Load:   collectLoad(),
		}
		c.mu.Lock()
		c.stats = initial
		c.mu.Unlock()
		c.readyOnce.Do(func() { close(c.readyCh) })

		// Probe GPU availability once, then complete the initial snapshot with
		// slower external probes (GPU + Network).
		probeGPU()
		initial.GPU = collectGPU()
		initial.Network = collectNetwork()
		c.mu.Lock()
		c.stats = initial
		c.mu.Unlock()
		if c.onUpdate != nil {
			c.onUpdate()
		}

		ticker := time.NewTicker(c.interval)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				c.collect()
				if c.onUpdate != nil {
					c.onUpdate()
				}
			case <-c.stopCh:
				return
			}
		}
	}()
}

// WaitInitial blocks until the initial fast local stats snapshot is populated,
// the collector stops, or timeout elapses. Returns immediately if the collector
// is nil or has not been started.
func (c *Collector) WaitInitial(timeout time.Duration) bool {
	if c == nil || !c.started.Load() {
		return false
	}
	select {
	case <-c.readyCh:
		return true
	case <-c.stopCh:
		return false
	default:
	}
	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.readyCh:
		return true
	case <-c.stopCh:
		return false
	case <-timer.C:
		return false
	}
}

// Stop terminates the background collection goroutine.
func (c *Collector) Stop() {
	close(c.stopCh)
}

// Get returns the latest cached stats snapshot.
func (c *Collector) Get() Stats {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stats
}

// collect runs one cycle of stat collection.
func (c *Collector) collect() {
	stats := Stats{
		CPU:     collectCPU(),
		Memory:  collectMemory(),
		Disk:    collectDisk(),
		Load:    collectLoad(),
		GPU:     collectGPU(),
		Network: collectNetwork(),
	}

	c.mu.Lock()
	c.stats = stats
	c.mu.Unlock()
}

// Collect runs a single collection cycle and returns the result.
// Useful for testing without starting the background goroutine.
func Collect() Stats {
	return Stats{
		CPU:     collectCPU(),
		Memory:  collectMemory(),
		Disk:    collectDisk(),
		Load:    collectLoad(),
		GPU:     collectGPU(),
		Network: collectNetwork(),
	}
}
