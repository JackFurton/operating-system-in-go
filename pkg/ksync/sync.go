// Package ksync provides kernel synchronization primitives (IRQ-safe SpinLock)
// and a Go-generic bounded IPC Channel[T] built on top of GoOS's scheduler.
package ksync

import (
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
)

// SpinLock provides IRQ-safe mutual exclusion on single-core preemptive EL1.
type SpinLock struct {
	locked    bool
	savedDAIF uint64
}

// Lock disables IRQs and acquires the lock.
func (s *SpinLock) Lock() {
	state := psci.SaveAndDisableIRQs()
	s.savedDAIF = state
	s.locked = true
}

// Unlock releases the lock and restores the previous IRQ mask.
func (s *SpinLock) Unlock() {
	state := s.savedDAIF
	s.locked = false
	psci.RestoreIRQs(state)
}

// Channel is a bounded FIFO ring-buffer IPC channel using Go generics.
// Safe for concurrent producer/consumer kernel tasks under preemption.
type Channel[T any] struct {
	lock  SpinLock
	buf   []T
	head  int
	tail  int
	count int
}

// NewChannel creates a bounded kernel IPC channel with the given capacity.
func NewChannel[T any](capacity int) *Channel[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &Channel[T]{
		buf: make([]T, capacity),
	}
}

// TrySend attempts to enqueue val without blocking.
func (c *Channel[T]) TrySend(val T) bool {
	c.lock.Lock()
	if c.count == len(c.buf) {
		c.lock.Unlock()
		return false
	}
	c.buf[c.head] = val
	c.head = (c.head + 1) % len(c.buf)
	c.count++
	c.lock.Unlock()
	return true
}

// Send enqueues val, yielding to the scheduler if the channel is full.
func (c *Channel[T]) Send(val T) {
	for !c.TrySend(val) {
		sched.Yield()
	}
}

// TryRecv attempts to dequeue a value without blocking.
func (c *Channel[T]) TryRecv() (T, bool) {
	c.lock.Lock()
	if c.count == 0 {
		var zero T
		c.lock.Unlock()
		return zero, false
	}
	val := c.buf[c.tail]
	c.tail = (c.tail + 1) % len(c.buf)
	c.count--
	c.lock.Unlock()
	return val, true
}

// Recv blocks (yielding to the scheduler) until a value arrives.
func (c *Channel[T]) Recv() T {
	for {
		if val, ok := c.TryRecv(); ok {
			return val
		}
		sched.Yield()
	}
}

// Len returns the number of queued elements.
func (c *Channel[T]) Len() int {
	c.lock.Lock()
	n := c.count
	c.lock.Unlock()
	return n
}
