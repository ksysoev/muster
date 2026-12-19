package engine

import "context"

// jobDone is a job that ended: what it found is recorded by settle, on the goroutine of the loop.
type jobDone struct {
	settle func(context.Context) error
	id     string
}

// startJobs returns the context of the jobs of one call of work, and clears what an earlier one left.
func (e *Engine) startJobs(ctx context.Context) context.Context {
	jobCtx, cancel := context.WithCancel(ctx)
	e.cancelJobs = cancel
	e.inflight = make(map[string]bool)

	return jobCtx
}

// stopJobs cancels the jobs that are still going and waits for them. What they found is dropped, as for a call that ctx
// canceled: nothing is recorded, and the next run asks again.
func (e *Engine) stopJobs() {
	e.cancelJobs()
	e.jobs.Wait()
	e.jobCtx = nil
}

// spawn runs call beside the loop and returns at once, unless a job with the same id is under way. The loop is not held
// up by a call that takes minutes, so the other workers keep being watched, and the slots freed. call gets the context of
// the jobs and returns what is to be recorded when it has ended. That runs on the goroutine of the loop, so that only it
// changes the state. call must not touch the state or the events. Outside work, call and what it returns run at once.
func (e *Engine) spawn(ctx context.Context, id string, call func(context.Context) func(context.Context) error) error {
	if e.jobCtx == nil || e.cfg.inline {
		return call(ctx)(ctx)
	}

	if e.inflight[id] {
		return nil
	}

	e.inflight[id] = true
	e.jobs.Add(1)

	go func() {
		defer e.jobs.Done()

		settle := call(e.jobCtx)

		select {
		case e.done <- jobDone{id: id, settle: settle}:
		case <-e.jobCtx.Done():
		}
	}()

	return nil
}

// collect settles the jobs that have ended, without waiting for the others.
func (e *Engine) collect(ctx context.Context) error {
	for {
		select {
		case d := <-e.done:
			if err := e.settleJob(ctx, d); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

// settleJob records what a job found.
func (e *Engine) settleJob(ctx context.Context, d jobDone) error {
	delete(e.inflight, d.id)

	return d.settle(ctx)
}
