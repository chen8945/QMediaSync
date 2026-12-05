package logstream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Message 是 tailer 发给订阅者的消息。
type Message struct {
	Type   string `json:"type"`
	Entry  Entry  `json:"entry"`
	Cursor int64  `json:"cursor,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Manager 管理按文件路径共享的 tailer。
type Manager struct {
	mu      sync.Mutex
	tailers map[string]*Tailer
}

// GlobalManager 是通用日志和同步任务详情共享的 tailer manager。
var GlobalManager = NewManager()

// NewManager 创建共享 tailer manager。
func NewManager() *Manager {
	return &Manager{tailers: make(map[string]*Tailer)}
}

var readEntriesFromCursor = ReadEntriesFromCursor

// Subscribe 订阅指定日志文件的新行。
func (m *Manager) Subscribe(ctx context.Context, path string, startCursor int64, buffer int, expectedFileID string) (<-chan Message, func(), error) {
	canonical, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	file, info, fileID, err := OpenFile(canonical, expectedFileID)
	if err != nil {
		return nil, nil, err
	}
	_ = file.Close()
	if startCursor < 0 || startCursor > info.Size() {
		return nil, nil, ErrCursorInvalid
	}
	if buffer <= 0 {
		buffer = 128
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		m.mu.Lock()
		tailer := m.tailers[canonical]
		if tailer != nil {
			select {
			case <-tailer.done:
				tailer = nil
			default:
			}
		}
		if tailer == nil {
			var created *Tailer
			created = newTailer(canonical, startCursor, func() {
				m.mu.Lock()
				if m.tailers[canonical] == created {
					delete(m.tailers, canonical)
				}
				m.mu.Unlock()
			})
			created.fileID = fileID
			m.tailers[canonical] = created
			tailer = created
			go tailer.run()
		}
		// 释放全局 Manager.mu 后再执行可能涉及磁盘补读的订阅过程，避免阻塞其他日志订阅与 onStop。
		m.mu.Unlock()

		ch, unsubscribe, stopped := tailer.subscribe(ctx, startCursor, buffer, fileID)
		if stopped {
			continue
		}
		tailer.stop()
		return ch, unsubscribe, nil
	}
}

// TailerCount 返回当前 tailer 数量，用于测试和诊断。
func (m *Manager) TailerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.tailers)
}

type subscriber struct {
	ch     chan Message
	cursor int64
	fileID string
	mu     sync.Mutex
	closed bool
}

// Tailer 负责单个文件路径的读取和广播。
type Tailer struct {
	path     string
	done     chan struct{}
	stopOnce sync.Once
	onStop   func()

	mu       sync.Mutex
	subs     map[*subscriber]struct{}
	cursor   int64
	leftover []byte
	fileID   string
}

func newTailer(path string, startCursor int64, onStop func()) *Tailer {
	return &Tailer{
		path:   path,
		done:   make(chan struct{}),
		onStop: onStop,
		subs:   make(map[*subscriber]struct{}),
		cursor: startCursor,
	}
}

func (t *Tailer) subscribe(ctx context.Context, startCursor int64, buffer int, fileID string) (<-chan Message, func(), bool) {
	sub := &subscriber{ch: make(chan Message, buffer), cursor: startCursor, fileID: fileID}
	if t.sendCatchUpWithStatus(sub, startCursor, true) {
		return nil, nil, true
	}

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			t.unsubscribe(sub)
		})
	}

	go func() {
		<-ctx.Done()
		unsubscribe()
	}()
	return sub.ch, unsubscribe, false
}

func (t *Tailer) sendCatchUp(sub *subscriber, startCursor int64) {
	t.sendCatchUpWithStatus(sub, startCursor, false)
}

func (t *Tailer) sendCatchUpWithStatus(sub *subscriber, startCursor int64, retryOnStop bool) bool {
	cursor := startCursor
	var expectedFileID string
	const maxCatchUpRounds = 4
	for round := range maxCatchUpRounds {
		t.mu.Lock()
		select {
		case <-t.done:
			t.mu.Unlock()
			if !retryOnStop {
				sub.resync("tailer_stopped")
			}
			return true
		default:
		}
		if (sub.fileID != "" && sub.fileID != t.fileID) || (expectedFileID != "" && expectedFileID != t.fileID) {
			t.mu.Unlock()
			sub.resync("log_file_rotated")
			return false
		}
		committedCursor := t.cursor - int64(len(t.leftover))
		if cursor >= committedCursor {
			// 已追平当前已提交位置，持锁完成订阅注册，避免后续广播越过补读记录。
			t.subs[sub] = struct{}{}
			t.mu.Unlock()
			return false
		}
		if round == maxCatchUpRounds-1 {
			t.mu.Unlock()
			sub.resync("catch_up_limit_reached")
			return false
		}
		expectedFileID = t.fileID
		t.mu.Unlock()

		// 磁盘补读在锁外执行，避免大文件或慢 I/O 阻塞该文件的其他读写或全局订阅。
		entries, nextCursor, _, err := readEntriesFromCursor(t.path, cursor, 500, expectedFileID)
		if err != nil {
			reason := "log_read_failed"
			if errors.Is(err, ErrCursorInvalid) {
				reason = "log_file_rotated"
			}
			sub.resync(reason)
			return false
		}
		for _, entry := range entries {
			if !sub.send(Message{Type: "log_append", Entry: entry, Cursor: entry.Cursor}) {
				sub.resync("subscriber_queue_full")
				return false
			}
		}
		if nextCursor < committedCursor {
			sub.resync("catch_up_limit_reached")
			return false
		}
		cursor = nextCursor
	}
	return false
}

func (t *Tailer) unsubscribe(sub *subscriber) {
	t.mu.Lock()
	if _, ok := t.subs[sub]; ok {
		delete(t.subs, sub)
		sub.close()
	}
	empty := len(t.subs) == 0
	t.mu.Unlock()
	if empty {
		t.stop()
	}
}

func (t *Tailer) stop() {
	t.mu.Lock()
	if len(t.subs) != 0 {
		t.mu.Unlock()
		return
	}
	stopped := false
	t.stopOnce.Do(func() {
		close(t.done)
		stopped = true
	})
	t.mu.Unlock()
	if stopped && t.onStop != nil {
		t.onStop()
	}
}

func (t *Tailer) run() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-t.done:
			return
		case <-ticker.C:
			t.readAvailable()
		}
	}
}

func (t *Tailer) readAvailable() {
	file, stat, fileID, err := OpenFile(t.path, "")
	if err != nil {
		if os.IsNotExist(err) {
			t.broadcast(Message{Type: "resync_required", Reason: "log_file_missing"})
			return
		}
		t.broadcast(Message{Type: "error", Reason: err.Error()})
		return
	}
	defer file.Close()

	t.mu.Lock()
	cursor := t.cursor
	rotated := t.fileID != "" && t.fileID != fileID
	t.fileID = fileID
	truncated := stat.Size() < cursor || rotated
	if truncated {
		t.cursor = 0
		t.leftover = nil
		reason := "log_file_truncated"
		if rotated {
			reason = "log_file_rotated"
		}
		for sub := range t.subs {
			sub.resync(reason)
			delete(t.subs, sub)
		}
		t.mu.Unlock()
		t.stop()
		return
	}
	t.mu.Unlock()
	if _, err := file.Seek(cursor, io.SeekStart); err != nil {
		t.broadcast(Message{Type: "error", Reason: err.Error()})
		return
	}

	reader := bufio.NewReader(file)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			t.mu.Lock()
			t.cursor += int64(len(line))
			cursor = t.cursor
			if line[len(line)-1] == '\n' {
				content := append(t.leftover, line[:len(line)-1]...)
				t.leftover = nil
				t.mu.Unlock()
				entry := ParseLine(string(content))
				entry.Cursor = cursor
				t.broadcast(Message{Type: "log_append", Entry: entry, Cursor: cursor})
			} else {
				t.leftover = append(t.leftover, line...)
				t.mu.Unlock()
			}
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			t.broadcast(Message{Type: "error", Reason: err.Error()})
			return
		}
	}
}

func (t *Tailer) broadcast(msg Message) {
	t.mu.Lock()
	for sub := range t.subs {
		if !sub.send(msg) {
			sub.resync("subscriber_queue_full")
			delete(t.subs, sub)
			sub.close()
		}
	}
	empty := len(t.subs) == 0
	t.mu.Unlock()
	if empty {
		t.stop()
	}
}

func (s *subscriber) send(msg Message) (sent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if msg.Type == "log_append" && msg.Cursor > 0 && msg.Cursor <= s.cursor {
		return true
	}
	defer func() {
		if recover() != nil {
			s.closed = true
			sent = false
		}
	}()
	select {
	case s.ch <- msg:
		if msg.Cursor > 0 {
			s.cursor = msg.Cursor
		}
		return true
	default:
		return false
	}
}

func (s *subscriber) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	defer func() {
		_ = recover()
	}()
	close(s.ch)
}

// resync 丢弃已失效的排队增量，为恢复提示留出位置后关闭慢订阅。
func (s *subscriber) resync(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	draining := true
	for draining {
		select {
		case <-s.ch:
		default:
			draining = false
		}
	}
	select {
	case s.ch <- Message{Type: "resync_required", Reason: reason}:
	default:
	}
	s.closed = true
	close(s.ch)
}
