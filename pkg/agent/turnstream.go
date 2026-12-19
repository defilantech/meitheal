package agent

import (
	"sync"
	"time"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
	"github.com/defilantech/meitheal/pkg/agent/oai"
)

// TurnEvent is one completed turn, as it happened.
type TurnEvent struct {
	// TaskKey identifies the AgenticTask (<namespace>/<name>) that produced
	// this turn, so subscribers filtering by ?task= never see cross-task bleed.
	TaskKey string `json:"taskKey,omitempty"`
	// Turn is the 1-based turn number this event completes.
	Turn int `json:"turn"`
	// Messages are the transcript entries appended during this turn: the
	// assistant message (including its tool_calls, which is what makes the
	// stream show WHAT the agent wrote rather than merely that it wrote) and
	// the tool results that followed.
	Messages []oai.Message `json:"messages"`
	// At is when the turn completed, so a viewer can show pacing. Decode at
	// ~14 tok/s on a 397B means minutes between turns; without timestamps a
	// stalled run and a slow one look identical.
	At time.Time `json:"at"`
}

// TurnStream fans completed turns out to live subscribers and keeps a bounded
// replay buffer so a subscriber that joins mid-run sees what it missed.
//
// It deliberately does NOT persist anything. The transcript ConfigMap remains
// the archive, written once at completion. Conflating the two is what forces
// today's truncation compromise: transcripts are capped at the 1 MiB ConfigMap
// budget and silently drop middle messages once a run gets long.
//
// A nil *TurnStream is usable: Publish is a no-op. That keeps the executor
// wiring unconditional even when streaming is disabled.
type TurnStream struct {
	mu sync.Mutex
	// currentTask is the <namespace>/<name> key of the run occupying ring.
	currentTask string
	// ring holds the most recent events, oldest first, capped at capacity.
	ring     []TurnEvent
	capacity int
	subs     map[*subscriber]struct{}
}

// ProgressEvent is live-only; it never occupies completed-turn replay capacity.
type ProgressEvent struct {
	TaskKey string `json:"taskKey,omitempty"`
	Turn    int    `json:"turn"`
	oai.Progress
	At time.Time `json:"at"`
}

type subscriber struct {
	taskFilter string
	progress   chan ProgressEvent
	ch         chan TurnEvent
	once       sync.Once
}

// NewTurnStream returns a stream retaining the last capacity turns for replay.
func NewTurnStream(capacity int) *TurnStream {
	if capacity < 1 {
		capacity = 1
	}
	return &TurnStream{
		ring:     make([]TurnEvent, 0, capacity),
		capacity: capacity,
		subs:     make(map[*subscriber]struct{}),
	}
}

// BeginTask resets the replay ring buffer for a new task execution so a late
// viewer attaching to Task B never replays buffered turns from a prior Task A.
func (s *TurnStream) BeginTask(taskKey string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentTask = taskKey
	s.ring = s.ring[:0]
}

// Publish records a completed turn and delivers it to current subscribers.
//
// NEVER BLOCKS. It runs on the loop's own goroutine via LoopConfig.OnTurn, so
// blocking here would stall the coder run itself. A subscriber whose buffer is
// full misses the event rather than holding up the agent; the replay buffer
// means a viewer that reconnects still catches up.
func (s *TurnStream) Publish(turn int, msgs []oai.Message) {
	s.PublishForTask("", turn, msgs)
}

// PublishForTask records a completed turn tagged with taskKey (falling back to
// the stream's currentTask when empty), redacting secrets before storage and
// fan-out.
func (s *TurnStream) PublishForTask(taskKey string, turn int, msgs []oai.Message) {
	if s == nil {
		return
	}
	// Deep copy + secret redaction: the loop hands us a slice of its live
	// transcript, which it keeps appending to.
	cp := redactMessages(msgs)

	s.mu.Lock()
	defer s.mu.Unlock()

	if taskKey == "" {
		taskKey = s.currentTask
	}
	ev := TurnEvent{TaskKey: taskKey, Turn: turn, Messages: cp, At: time.Now()}

	if len(s.ring) == s.capacity {
		s.ring = append(s.ring[:0], s.ring[1:]...)
	}
	s.ring = append(s.ring, ev)

	for sub := range s.subs {
		if sub.taskFilter != "" && ev.TaskKey != "" && sub.taskFilter != ev.TaskKey {
			continue
		}
		// A completed turn supersedes its pending progress.
		select {
		case <-sub.progress:
		default:
		}
		select {
		case sub.ch <- ev:
		default: // slow consumer; drop rather than stall the loop
		}
	}
}

// PublishTurn matches the LoopConfig.OnTurn signature so it can be assigned
// directly, including from a nil *TurnStream.
func (s *TurnStream) PublishTurn(turn int, msgs []oai.Message) {
	s.Publish(turn, msgs)
}

// Subscribe returns a channel delivering the replay buffer followed by live
// turns, and a cancel func that unsubscribes. cancel is idempotent, so an HTTP
// handler can defer it and also return early.
//
// The replay is loaded into the channel buffer under the same lock that
// registers the subscriber, so no turn is missed or duplicated across the
// replay-to-live handover.
func (s *TurnStream) Subscribe() (<-chan TurnEvent, func()) {
	sub, cancel := s.subscribe(false)
	return sub.ch, cancel
}

func (s *TurnStream) subscribe(withProgress bool) (*subscriber, func()) {
	return s.subscribeFiltered(withProgress, "")
}

func (s *TurnStream) subscribeFiltered(withProgress bool, taskFilter string) (*subscriber, func()) {
	if s == nil {
		ch := make(chan TurnEvent)
		close(ch)
		return &subscriber{ch: ch}, func() {}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Buffer the backlog plus headroom for live turns arriving while the
	// consumer works through it.
	sub := &subscriber{
		taskFilter: taskFilter,
		ch:         make(chan TurnEvent, len(s.ring)+s.capacity),
	}
	if withProgress {
		sub.progress = make(chan ProgressEvent, 1)
	}
	for _, ev := range s.ring {
		if taskFilter != "" && ev.TaskKey != "" && ev.TaskKey != taskFilter {
			continue
		}
		sub.ch <- ev
	}
	s.subs[sub] = struct{}{}

	return sub, func() {
		sub.once.Do(func() {
			s.mu.Lock()
			delete(s.subs, sub)
			s.mu.Unlock()
			close(sub.ch)
			if sub.progress != nil {
				close(sub.progress)
			}
		})
	}
}

// SubscriberCount reports the number of live subscribers.
func (s *TurnStream) SubscriberCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs)
}

// turnHook returns the LoopConfig.OnTurn hook for this executor's stream, or
// nil when no stream is attached.
//
// The nil case must stay NIL rather than a method value on a nil *TurnStream.
// PublishTurn is safe to call on a nil receiver, but a method value is still a
// non-nil func, so returning one unconditionally would make the loop's flusher
// reslice the transcript on every turn of every run nobody is watching. The
// loop checks this hook against nil precisely so an unwatched run pays nothing.
func (e *NativeAgentLoopExecutor) turnHook() func(int, []oai.Message) {
	if e.Stream == nil {
		return nil
	}
	return e.Stream.PublishTurn
}

func streamTaskKey(task *meithealv1alpha1.AgenticTask) string {
	if task == nil {
		return ""
	}
	if task.Namespace == "" {
		return task.Name
	}
	return task.Namespace + "/" + task.Name
}

func (e *NativeAgentLoopExecutor) turnHookForTask(task *meithealv1alpha1.AgenticTask) func(int, []oai.Message) {
	if e.Stream == nil {
		return nil
	}
	key := streamTaskKey(task)
	e.Stream.BeginTask(key)
	return func(turn int, msgs []oai.Message) {
		e.Stream.PublishForTask(key, turn, msgs)
	}
}

// PublishProgress keeps only the latest pending progress for each live viewer,
// independently of completed turns. A slow viewer cannot stall generation.
func (s *TurnStream) PublishProgress(turn int, progress oai.Progress) {
	s.PublishProgressForTask("", turn, progress)
}

// PublishProgressForTask publishes an in-turn decode progress heartbeat scoped
// to taskKey.
func (s *TurnStream) PublishProgressForTask(taskKey string, turn int, progress oai.Progress) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if taskKey == "" {
		taskKey = s.currentTask
	}
	ev := ProgressEvent{TaskKey: taskKey, Turn: turn, Progress: progress, At: time.Now()}
	for sub := range s.subs {
		if sub.progress == nil {
			continue
		}
		if sub.taskFilter != "" && ev.TaskKey != "" && sub.taskFilter != ev.TaskKey {
			continue
		}
		select {
		case <-sub.progress:
		default:
		}
		// Publishers hold mu, so the drained buffer always has a free slot.
		sub.progress <- ev
	}
}

func (e *NativeAgentLoopExecutor) progressHook() func(int, oai.Progress) {
	if e.Stream == nil {
		return nil
	}
	return e.Stream.PublishProgress
}

func (e *NativeAgentLoopExecutor) progressHookForTask(task *meithealv1alpha1.AgenticTask) func(int, oai.Progress) {
	if e.Stream == nil {
		return nil
	}
	key := streamTaskKey(task)
	return func(turn int, progress oai.Progress) {
		e.Stream.PublishProgressForTask(key, turn, progress)
	}
}
