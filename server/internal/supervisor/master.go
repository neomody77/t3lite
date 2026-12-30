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
	control   *generation
	launcher  Version
}

func (m *master) report(phase, id string, err error) Status {
	status := Status{MasterPID: os.Getpid(), Version: m.state.Active(), Phase: phase, UpdateID: id}
	if m.control != nil {
		status.ControlPID = m.control.cmd.Process.Pid
		status.ControlVersion = m.control.version
	}
	if m.active != nil {
		status.WorkerPID = m.active.cmd.Process.Pid
	}
	if err != nil {
		status.Error = err.Error()
	}
	m.ctl.set(status)
	return status
}

func (m *master) startControl() error {
	v := m.state.Active()
	if !m.state.record.VersionedControl && m.launcher.Path != "" {
		v = m.launcher
	}
	g, err := startControl(v)
	if err == nil {
		m.control = g
	}
	return err
}

func (m *master) boot(ctx context.Context) error {
	if m.control == nil {
		if err := m.startControl(); err != nil {
			return err
		}
	}
	return m.launch(ctx, "boot")
}

func (m *master) launch(ctx context.Context, event string) error {
	action, err := m.control.next(feedback{Event: event})
	if err != nil && ctx.Err() == nil {
		// The retained controller can die while the upgrade owns the event loop.
		// Only retry the authorization: no worker has been launched yet.
		m.control.close()
		m.control = nil
		if restartErr := m.startControl(); restartErr != nil {
			return errors.Join(err, restartErr)
		}
		action, err = m.control.next(feedback{Event: event})
	}
	if err != nil {
		return err
	}
	if action != "boot" {
		return fmt.Errorf("controller refused worker restart: %s", action)
	}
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
	if r.next.Path == m.state.Active().Path {
		previous := m.ctl.get()
		previous.Error = "stage the new worker at a distinct immutable path"
		r.reply <- previous
		return nil
	}
	m.report("preflight", id, nil)
	candidate, err := startControl(r.next)
	if err != nil {
		r.reply <- m.report("rejected", id, err)
		return nil
	}
	old := m.control
	m.control = candidate
	var trial *process
	var admin *os.File
	var drained, prepared, replied bool
	defer func() {
		if admin != nil {
			admin.Close()
		}
		if trial != nil {
			trial.stop()
		}
		if m.control == candidate {
			old.close()
		} else {
			candidate.close()
		}
	}()

	// A controller can choose migration and retry policy, but it
	// cannot bypass the bootstrap's single-writer and commit fences.
	f := feedback{Event: "upgrade", ActiveStorage: m.active.storage}
	for err == nil {
		var action string
		action, err = candidate.next(f)
		if err != nil {
			break
		}
		err = ctx.Err()
		if err != nil {
			break
		}
		switch {
		case action == "preflight" && trial == nil:
			trial, err = startCandidate(ctx, r.next, m.cfg, m.lock, m.listeners)
			if err == nil {
				f.Event, f.TrialStorage = "preflight", trial.storage
				r.reply <- m.report("waiting-idle", id, nil)
				replied = true
			}
		case action == "drain" && trial != nil && !drained:
			err = m.active.exchange(ctx, "drain", "drained", 10*time.Second)
			if errors.Is(err, errBusy) {
				f.Event, err = "busy", nil
			} else if err == nil {
				f.Event, drained = "drained", true
			} else {
				// An interrupted exchange leaves the worker's admission state unknown.
				m.control = old
				return err
			}
		case action == "retry" && f.Event == "busy":
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-candidate.done:
				err = errors.New("candidate control exited")
			case <-trial.done:
				err = errors.New("preflight worker exited")
			case <-m.active.done:
				err = errors.New("current worker exited during drain")
			case <-time.After(100 * time.Millisecond):
				f.Event = "retry"
			}
		case (action == "begin-shared" || action == "begin-snapshot") && drained && admin == nil:
			admin, err = lockFile(m.cfg.BaseDir, "admin.lock", true)
			if err == nil {
				if action == "begin-snapshot" {
					f.TrialStorage = 0
				}
				err = m.state.begin(r.next, m.active.storage, f.TrialStorage)
				f.Event = "begun"
			}
		case action == "stop" && f.Event == "begun":
			m.report("draining", id, nil)
			err = m.active.stop()
			m.active = nil
			f.Event, f.TrialStorage = "stopped", m.state.record.SharedStorage
		case action == "snapshot" && f.Event == "stopped" && m.state.record.SharedStorage == 0:
			m.report("snapshot", id, nil)
			err = m.state.Snapshot()
			f.Event = "snapshot"
		case action == "prepare" && m.active == nil && !prepared && (m.state.record.SharedStorage != 0 || m.state.record.Snapshot != nil):
			m.report("preparing", id, nil)
			err = trial.prepare(ctx)
			f.Event, prepared = "prepared", err == nil
		case action == "commit" && prepared:
			err = m.state.Commit()
			if err == nil {
				// Never rewind storage once the new worker may have admitted work.
				m.active, trial = trial, nil
				if err = m.active.activate(ctx); err != nil {
					return fmt.Errorf("committed worker failed activation: %w", err)
				}
				m.report("committed", id, nil)
				return nil
			}
		default:
			err = fmt.Errorf("invalid control action %q after %s", action, f.Event)
		}
	}
	m.control = old
	if trial != nil {
		trial.stop()
		trial = nil
	}
	if m.active == nil {
		m.report("restoring", id, err)
	}
	if admin != nil && (m.active == nil || m.state.record.Pending != nil) {
		if restoreErr := m.state.Rollback(); restoreErr != nil {
			return errors.Join(err, restoreErr)
		}
	}
	if m.active == nil {
		if bootErr := m.boot(ctx); bootErr != nil {
			return errors.Join(err, bootErr)
		}
		m.report("rolled-back", id, err)
	} else {
		if drained {
			if resumeErr := m.active.exchange(ctx, "resume", "ready", 10*time.Second); resumeErr != nil {
				return resumeErr
			}
		}
		status := m.report("rejected", id, err)
		if !replied {
			r.reply <- status
		}
	}
	return nil
}

// Run holds the ingress, worker pipes and locks for the service lifetime.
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
	m := master{cfg: cfg, lock: lock, listeners: listeners, state: state, ctl: ctl, launcher: initial}
	defer func() {
		if m.active != nil {
			m.active.stop()
		}
		m.control.close()
	}()
	m.report("starting", "", nil)
	if err = m.boot(ctx); err != nil {
		return err
	}
	if err = ready(m.report("ready", "", nil)); err != nil {
		return err
	}
	var retry <-chan time.Time
	for {
		var exited <-chan struct{}
		if m.control != nil {
			exited = m.control.done
		}
		select {
		case <-ctx.Done():
			return nil
		case r := <-ctl.requests:
			if err = m.upgrade(ctx, r); err != nil {
				return err
			}
			if m.control != nil {
				retry = nil
			}
		case <-exited:
			m.control.close()
			m.control = nil
			m.report("restarting-control", "", nil)
			retry = time.After(250 * time.Millisecond)
		case <-retry:
			if err = m.startControl(); err != nil {
				m.report("restarting-control", "", err)
				retry = time.After(time.Second)
			} else {
				retry = nil
				m.report("ready", "", nil)
			}
		case <-m.active.done:
			if ctx.Err() != nil {
				return nil
			}
			m.active.stop()
			m.active = nil
			m.report("restarting", "", nil)
			if m.control == nil {
				if err = m.startControl(); err != nil {
					return err
				}
				retry = nil
			}
			if err = m.launch(ctx, "worker-exit"); err != nil {
				return err
			}
			m.report("ready", "", nil)
		}
	}
}
