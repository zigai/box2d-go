// SPDX-FileCopyrightText: 2026 Erin Catto
// SPDX-License-Identifier: MIT

package scheduler

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/zigai/box2d-go/internal/core"
	"github.com/zigai/box2d-go/internal/timer"
)

const (
	taskFree taskStatus = iota
	taskPending
	taskClaimed
	taskComplete
)

type taskStatus int

type task struct {
	callback func()
	status   atomic.Int32
	seq      atomic.Uint64
}

type workerContext struct {
	scheduler   *Scheduler
	threadIndex int
}

type Scheduler struct {
	mu             sync.Mutex
	threads        []*thread
	workerContexts []workerContext
	workerCount    int
	threadCount    int
	tasks          []task
	nextSlot       atomic.Int32
	taskLimit      atomic.Int32
	taskSemaphore  *semaphore
	shutdown       atomic.Int32
}

// New starts workerCount-1 worker goroutines that run tasks alongside the caller.
// At most taskCapacity tasks can be enqueued between resets.
func New(workerCount int, taskCapacity int) *Scheduler {
	core.Assert(0 < workerCount, "0 < workerCount")

	s := &Scheduler{
		threads:        make([]*thread, workerCount-1),
		workerContexts: make([]workerContext, workerCount-1),
		workerCount:    workerCount,
		threadCount:    workerCount - 1,
		tasks:          make([]task, taskCapacity),
		taskSemaphore:  createSemaphore(0),
	}
	for i := range s.threadCount {
		context := &s.workerContexts[i]
		context.scheduler = s
		context.threadIndex = i + 1
		s.threads[i] = createThread(
			func() { workerMain(context) },
			fmt.Sprintf("box2d_worker_%02d", i+1),
		)
	}

	return s
}

func workerMain(context *workerContext) {
	s := context.scheduler
	for {
		waitSemaphore(s.taskSemaphore)

		if s.shutdown.Load() != 0 {
			return
		}

		for s.executeOne() {
		}
	}
}

func (s *Scheduler) Destroy() {
	s.shutdown.Store(1)

	for range s.threadCount {
		signalSemaphore(s.taskSemaphore)
	}

	for i := range s.threadCount {
		joinThread(s.threads[i])
		s.threads[i] = nil
	}

	for i := range s.tasks {
		s.tasks[i].callback = nil
	}

	destroySemaphore(s.taskSemaphore)
}

func (s *Scheduler) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()

	limit := int(s.taskLimit.Load())
	maxClaimed := -1

	for i := range limit {
		t := &s.tasks[i]
		if t.status.CompareAndSwap(int32(taskPending), int32(taskFree)) {
			t.callback = nil
			continue
		}

		if t.status.Load() == int32(taskClaimed) {
			maxClaimed = i
		}
	}

	s.taskLimit.Store(int32(maxClaimed + 1))
	s.nextSlot.Store(0)
}

// Enqueue schedules callback and returns a function that blocks until it has run,
// helping with pending tasks while it waits.
func (s *Scheduler) Enqueue(callback func()) func() {
	s.mu.Lock()

	n := len(s.tasks)
	start := int(s.nextSlot.Load())
	slot := -1

	for offset := range n {
		idx := (start + offset) % n
		st := s.tasks[idx].status.Load()

		if st == int32(taskFree) || st == int32(taskComplete) {
			slot = idx
			break
		}
	}

	core.Assert(slot >= 0, "slot < B2_MAX_TASKS")

	t := &s.tasks[slot]
	seq := t.seq.Add(1)
	t.callback = callback

	if slot+1 > int(s.taskLimit.Load()) {
		s.taskLimit.Store(int32(slot + 1))
	}

	s.nextSlot.Store(int32((slot + 1) % n))
	t.status.Store(int32(taskPending))
	s.mu.Unlock()

	signalSemaphore(s.taskSemaphore)

	return func() { s.finishTask(t, seq) }
}

// WorkerDone returns, for each live worker goroutine, a channel closed when it exits.
func (s *Scheduler) WorkerDone() []<-chan struct{} {
	var done []<-chan struct{}

	for _, worker := range s.threads {
		if worker != nil {
			done = append(done, worker.done)
		}
	}

	return done
}

// RetainsCallbacks reports whether any task slot still references its callback.
func (s *Scheduler) RetainsCallbacks() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.tasks {
		if s.tasks[i].callback != nil {
			return true
		}
	}

	return false
}

func (s *Scheduler) executeOne() bool {
	taskCount := int(s.taskLimit.Load())
	for i := range taskCount {
		task := &s.tasks[i]
		if !task.status.CompareAndSwap(int32(taskPending), int32(taskClaimed)) {
			continue
		}

		task.callback()
		task.callback = nil
		task.status.Store(int32(taskComplete))

		return true
	}

	return false
}

func (s *Scheduler) finishTask(task *task, seq uint64) {
	if task == nil {
		return
	}

	for {
		status := task.status.Load()
		if task.seq.Load() != seq {
			return
		}

		if status == int32(taskComplete) || status == int32(taskFree) {
			return
		}

		if !s.executeOne() {
			timer.Yield()
		}
	}
}
