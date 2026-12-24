package executor

import (
	"sync"
	"time"
)

// Event 是实时推送给前端 SSE 的执行事件。
type Event struct {
	Type      string    `json:"type"`
	PlanID    string    `json:"planId"`
	RunID     string    `json:"runId,omitempty"`
	Project   string    `json:"project,omitempty"`
	WaveIndex int       `json:"waveIndex,omitempty"`
	Server    string    `json:"server,omitempty"`
	Phase     string    `json:"phase,omitempty"`
	StepName  string    `json:"stepName,omitempty"`
	Status    string    `json:"status,omitempty"`
	ExitCode  int       `json:"exitCode,omitempty"`
	Output    string    `json:"output,omitempty"`
	Message   string    `json:"message,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// EventBus 提供并发安全的进程内事件订阅与广播。
type EventBus struct {
	mu   sync.RWMutex
	subs map[int]chan Event
	next int
}

// NewEventBus 创建一个事件总线。
func NewEventBus() *EventBus {
	return &EventBus{subs: make(map[int]chan Event)}
}

// Subscribe 注册一个订阅者，返回只读通道与取消函数。
func (b *EventBus) Subscribe() (<-chan Event, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := b.next
	b.next++
	ch := make(chan Event, 64)
	b.subs[id] = ch
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
	}
}

// Publish 非阻塞广播事件，防止慢客户端阻塞执行器。
func (b *EventBus) Publish(ev Event) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}
