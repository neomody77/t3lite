package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

type master struct {
	cfg       Config
	state     *State
	listeners *Listeners
	lock      *os.File
	ctl       *controller
	active    *process
}

func (m *master) report(phase, id string, err error) Status {
	status := Status{MasterPID: os.Getpid(), Version: m.state.Active(), Phase: phase, UpdateID: id}
	if m.active != nil {
		status.WorkerPID = m.active.cmd.Process.Pid
	}
	if err != nil {
		status.Error = err.Error()
	}
	m.ctl.set(status)
	return status
}

func (m *master) boot(ctx context.Context) error {
	p, err := startCandidate(ctx, m.state.Active(), m.cfg, m.lock, m.listeners)
	if err != nil {
		return err
	}
	if err = p.prepare(ctx); err == nil {
		err = p.activate(ctx)
	}
	if err != nil {
		p.stop()
		return err
	}
	m.active = p
	return nil
}

func (m *master) upgrade(ctx context.Context, r request) error {
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	previous := m.ctl.get()
	reject := func(err error) { previous.Error = err.Error(); r.reply <- previous }
	if r.next.Path == m.state.Active().Path {
		reject(errors.New("stage the new worker at a distinct immutable path"))
		return nil
	}
	m.report("preflight", id, nil)
	trial, err := startCandidate(ctx, r.next, m.cfg, m.lock, m.listeners)
	if err != nil {
		r.reply <- m.report("rejected", id, err)
		return nil
	}
	defer func() {
		if trial != nil {
			trial.stop()
		}
	}()
	r.reply <- m.report("waiting-idle", id, nil)
	deadline := time.Now().Add(15 * time.Minute)
	for {
		err = m.active.exchange(ctx, "drain", "drained", 10*time.Second)
		if err == nil {
			break
		}
		if !errors.Is(err, errBusy) {
			return err
		}
		if time.Now().After(deadline) {
			m.report("busy-timeout", id, err)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-trial.done:
			m.report("rejected", id, errors.New("preflight worker exited"))
			return nil
		case <-m.active.done:
			return errors.New("current worker exited during drain")
		case <-time.After(4 * time.Second):
		}
	}
	// CLI auth writes are permitted while serving, but not during the snapshot or trial.
	admin, err := lockFile(m.cfg.BaseDir, "admin.lock", true)
	if err == nil {
		defer admin.Close()
		err = m.state.Begin(r.next)
	}
	if err != nil {
		if resumeErr := m.active.exchange(ctx, "resume", "ready", 10*time.Second); resumeErr != nil {
			return resumeErr
		}
		m.report("rejected", id, err)
		return nil
	}
	m.report("draining", id, nil)
	err = m.active.stop()
	m.active = nil
	if err == nil {
		m.report("snapshot", id, nil)
		err = m.state.Snapshot()
	}
	if err == nil {
		m.report("preparing", id, nil)
		err = trial.prepare(ctx)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = m.state.Commit()
	}
	if err != nil {
		trial.stop()
		trial = nil
		m.report("restoring", id, err)
		if restoreErr := m.state.Rollback(); restoreErr != nil {
			return errors.Join(err, restoreErr)
		}
		if bootErr := m.boot(ctx); bootErr != nil {
			return errors.Join(err, bootErr)
		}
		m.report("rolled-back", id, err)
		return nil
	}
	// Never rewind storage after committed: the child may already have admitted work.
	m.active = trial
	trial = nil
	if err = m.active.activate(ctx); err != nil {
		return fmt.Errorf("committed worker failed activation: %w", err)
	}
	m.report("committed", id, nil)
	return nil
}

// Run owns the listeners for the whole service lifetime. The OS service manager
// remains responsible for restarting a failed master, not for individual updates.
func Run(ctx context.Context, cfg Config, lock *os.File, listeners *Listeners, initial Version, ready func(Status) error) error {
	admin, err := lockFile(cfg.BaseDir, "admin.lock", true)
	if err != nil {
		return err
	}
	state, err := OpenState(cfg.BaseDir, initial)
	admin.Close()
	if err != nil {
		return err
	}
	ctl, err := openControl(cfg.BaseDir)
	if err != nil {
		return err
	}
	defer ctl.close()
	m := master{cfg: cfg, lock: lock, listeners: listeners, state: state, ctl: ctl}
	m.report("starting", "", nil)
	if err = m.boot(ctx); err != nil {
		return err
	}
	defer func() {
		if m.active != nil {
			m.active.stop()
		}
	}()
	if err = ready(m.report("ready", "", nil)); err != nil {
		return err
	}
	var lastCrash time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case r := <-ctl.requests:
			if err = m.upgrade(ctx, r); err != nil {
				return err
			}
		case <-m.active.done:
			if ctx.Err() != nil {
				return nil
			}
			m.active.stop()
			m.active = nil
			if time.Since(lastCrash) < 30*time.Second {
				return errors.New("repeated worker exits; refusing a restart loop")
			}
			lastCrash = time.Now()
			m.report("restarting", "", nil)
			if err = m.boot(ctx); err != nil {
				return err
			}
			m.report("ready", "", nil)
		}
	}
}
