// Package ksync provides kernel synchronization primitives (IRQ-safe ARMv8
// hardware SpinLock) and a Go-generic bounded IPC Channel[T] backed by real
// scheduler wait-queue blocking.
package ksync

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
)

// SpinLock provides IRQ-safe, SMP-safe mutual exclusion using ARMv8 ldaxr/stlxr.
type SpinLock struct {
	state     uint32
	savedDAIF uint64
}

// Lock disables IRQs on the local core and acquires the hardware spinlock.
func (s *SpinLock) Lock() {
	daif := psci.SaveAndDisableIRQs()
	mm.RawSpinLock(&s.state)
	s.savedDAIF = daif
}

// Unlock releases the hardware spinlock and restores the previous IRQ mask.
func (s *SpinLock) Unlock() {
	daif := s.savedDAIF
	mm.RawSpinUnlock(&s.state)
	psci.RestoreIRQs(daif)
}

// SleepOn atomically releases the spinlock and blocks the calling task on waitKey
// without a lost-wakeup window, then restores the saved IRQ mask upon wakeup.
// Caller must hold s.Lock().
func (s *SpinLock) SleepOn(waitKey uintptr) {
	daif := s.savedDAIF
	sched.BlockUnlock(waitKey, &s.state)
	psci.RestoreIRQs(daif)
}

// Channel is a bounded FIFO ring-buffer IPC channel using Go generics.
// Safe for concurrent producer/consumer kernel tasks under preemption and SMP;
// blocked Send/Recv calls sleep on scheduler wait queues instead of spin-yielding.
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

func (c *Channel[T]) sendWaitKey() uintptr {
	return uintptr(unsafe.Pointer(&c.head))
}

func (c *Channel[T]) recvWaitKey() uintptr {
	return uintptr(unsafe.Pointer(&c.tail))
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
	sched.WakeOne(c.recvWaitKey())
	return true
}

// Send enqueues val, blocking on the channel's wait queue if full.
func (c *Channel[T]) Send(val T) {
	for {
		c.lock.Lock()
		if c.count < len(c.buf) {
			c.buf[c.head] = val
			c.head = (c.head + 1) % len(c.buf)
			c.count++
			c.lock.Unlock()
			sched.WakeOne(c.recvWaitKey())
			return
		}
		c.lock.SleepOn(c.sendWaitKey())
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
	sched.WakeOne(c.sendWaitKey())
	return val, true
}

// Recv blocks on the channel's wait queue until a value arrives.
func (c *Channel[T]) Recv() T {
	for {
		c.lock.Lock()
		if c.count > 0 {
			val := c.buf[c.tail]
			c.tail = (c.tail + 1) % len(c.buf)
			c.count--
			c.lock.Unlock()
			sched.WakeOne(c.sendWaitKey())
			return val
		}
		c.lock.SleepOn(c.recvWaitKey())
	}
}

// Len returns the number of queued elements.
func (c *Channel[T]) Len() int {
	c.lock.Lock()
	n := c.count
	c.lock.Unlock()
	return n
}
