package perch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
)

const (
	// colibriStartTimeout covers loading a model of about 20 GB.
	colibriStartTimeout = 15 * time.Minute
	colibriPoll         = 2 * time.Second
	// colibriStopTimeout covers `coli stop`, which gives the engine 30 s to
	// drain before it forces it.
	colibriStopTimeout = 2 * time.Minute
	// idleLimit is measured on the Clock; idleCheck is how often, in real
	// time, Perch looks.
	idleLimit = 10 * time.Minute
	idleCheck = 200 * time.Millisecond
)

// managedColibri is the managed Local endpoint: the colibri Perch starts
// through the Colibri port when a call needs it.
type managedColibri struct {
	colibri Colibri
	clock   Clock
	config  *localConfig

	mu      sync.Mutex
	server  *ColibriServer
	busy    int
	lastUse time.Time
}

// openLocal stops a colibri a crashed Perch left running, then prepares the
// managed Local endpoint when the config uses it.
func openLocal(config *machineConfig, options Options) error {
	if options.Colibri != nil {
		if err := stopOrphan(options.Colibri); err != nil {
			return err
		}
	}
	if config.Local == nil || config.Local.Mode != "managed" {
		return nil
	}
	return openManaged(config.Local, options.Colibri, options.Clock)
}

// stopOrphan stops the colibri machine state records when the Perch that
// started it is gone.
func stopOrphan(colibri Colibri) error {
	state, err := loadLocalState()
	if err != nil {
		return fmt.Errorf("machine state: %w", err)
	}
	orphan := state.Running
	if orphan == nil || (orphan.Owner != os.Getpid() && processAlive(orphan.Owner)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), colibriStopTimeout)
	defer cancel()
	if err := colibri.Stop(ctx, ColibriServer{PID: orphan.PID, URL: orphan.URL}); err != nil {
		return fmt.Errorf("stop the colibri (pid %d) a crashed Perch left running: %w", orphan.PID, err)
	}
	return updateLocalState(func(state *localState) { state.Running = nil })
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// closeLocal stops the managed colibri this Perch started. It runs even when
// ctx is cancelled: Perch must not exit leaving colibri's memory held.
func closeLocal(ctx context.Context, config machineConfig) error {
	if config.Local == nil || config.Local.managed == nil {
		return nil
	}
	m := config.Local.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopNow(ctx)
}

func (l *localConfig) name() string {
	if l.managed != nil {
		return "managed colibri"
	}
	return l.URL
}

// openManaged prepares the managed Local endpoint, creating the per-machine
// API token on first use.
func openManaged(config *localConfig, colibri Colibri, clock Clock) error {
	if colibri == nil {
		return fmt.Errorf("the managed Local endpoint needs the Colibri port")
	}
	var token string
	err := updateLocalState(func(state *localState) {
		if state.Token == "" {
			secret := make([]byte, 32)
			if _, err := rand.Read(secret); err != nil {
				panic(err) // crypto/rand never fails on supported platforms.
			}
			state.Token = hex.EncodeToString(secret)
		}
		token = state.Token
	})
	if err != nil {
		return fmt.Errorf("machine state: %w", err)
	}
	config.token = token
	if clock == nil {
		clock = WallClock{}
	}
	config.managed = &managedColibri{colibri: colibri, clock: clock, config: config}
	return nil
}

// use starts colibri unless it is running, and points the config at the URL
// colibri reports. release ends the use.
func (m *managedColibri) use(ctx context.Context) (release func(), err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server == nil {
		server, err := m.start(ctx)
		if err != nil {
			return nil, err
		}
		m.server = &server
		m.config.URL = server.URL
		go m.watch(server.PID)
		if _, _, err := identify(ctx, m.config); err != nil {
			return nil, errors.Join(err, m.stopLocked(context.WithoutCancel(ctx)))
		}
	}
	m.busy++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.busy--
		m.lastUse = m.clock.Now()
	}, nil
}

// watch stops the colibri with pid once it has been idle for idleLimit.
func (m *managedColibri) watch(pid int) {
	ticker := time.NewTicker(idleCheck)
	defer ticker.Stop()
	for range ticker.C {
		m.mu.Lock()
		if m.server == nil || m.server.PID != pid {
			m.mu.Unlock()
			return
		}
		if m.busy == 0 && m.clock.Now().Sub(m.lastUse) >= idleLimit {
			// A failed stop is retried when Perch exits.
			_ = m.stopNow(context.Background())
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
	}
}

func (m *managedColibri) start(ctx context.Context) (ColibriServer, error) {
	// `coli start` reports a running server instead of starting one; Perch
	// must not use or stop a colibri the developer runs.
	server, err := m.colibri.Status(ctx)
	if err != nil {
		return server, fmt.Errorf("colibri status: %w", err)
	}
	if server.State == "ready" || server.State == "loading" {
		return server, fmt.Errorf("colibri is already running (pid %d) but Perch did not start it; "+
			"stop it, or use it with local.mode = \"external\" and local.url", server.PID)
	}
	server, err = m.colibri.Start(ctx, m.config.token)
	if err != nil {
		return server, fmt.Errorf("start colibri: %w", err)
	}
	if err := updateLocalState(func(state *localState) {
		state.Running = &managedRecord{URL: server.URL, PID: server.PID, Owner: os.Getpid()}
	}); err != nil {
		return server, fmt.Errorf("machine state: %w", err)
	}
	ready, err := m.waitReady(ctx, server)
	if err != nil {
		m.server = &server
		return server, errors.Join(err, m.stopNow(ctx))
	}
	return ready, nil
}

func (m *managedColibri) waitReady(ctx context.Context, server ColibriServer) (ColibriServer, error) {
	ctx, cancel := context.WithTimeout(ctx, colibriStartTimeout)
	defer cancel()
	pid := server.PID
	for server.State != "ready" {
		if server.State == "stopped" {
			return server, fmt.Errorf("colibri stopped while loading")
		}
		select {
		case <-ctx.Done():
			return server, fmt.Errorf("colibri did not become ready: %w", ctx.Err())
		case <-time.After(colibriPoll):
		}
		var err error
		if server, err = m.colibri.Status(ctx); err != nil {
			return server, fmt.Errorf("colibri status: %w", err)
		}
	}
	if server.PID == 0 {
		server.PID = pid
	}
	return server, nil
}

// stopNow stops colibri even when ctx is cancelled; m.mu must be held.
func (m *managedColibri) stopNow(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), colibriStopTimeout)
	defer cancel()
	return m.stopLocked(ctx)
}

func (m *managedColibri) stopLocked(ctx context.Context) error {
	if m.server == nil {
		return nil
	}
	if err := m.colibri.Stop(ctx, *m.server); err != nil {
		return fmt.Errorf("stop colibri: %w", err)
	}
	m.server = nil
	if err := updateLocalState(func(state *localState) { state.Running = nil }); err != nil {
		return fmt.Errorf("machine state: %w", err)
	}
	return nil
}
