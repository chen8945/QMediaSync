package logstream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	defaultSafetyPollInterval   = 3 * time.Second
	defaultFallbackPollInterval = 250 * time.Millisecond
	defaultRotateGraceDuration  = 40 * time.Millisecond
	broadcastBatchLimit         = 64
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
	live    map[*Tailer]struct{}
}

// GlobalManager 是通用日志和同步任务详情共享的 tailer manager。
var GlobalManager = NewManager()

// NewManager 创建共享 tailer manager。
func NewManager() *Manager {
	return &Manager{
		tailers: make(map[string]*Tailer),
		live:    make(map[*Tailer]struct{}),
	}
}

var (
	readEntriesFromCursor = ReadEntriesFromCursor
	newFSWatcher          = fsnotify.NewWatcher
	safetyPollInterval    = defaultSafetyPollInterval
	fallbackPollInterval  = defaultFallbackPollInterval
	rotateGraceDuration   = defaultRotateGraceDuration
)

// Subscribe 订阅指定日志文件的新行。
func (m *Manager) Subscribe(ctx context.Context, path string, startCursor int64, buffer int, expectedFileID string) (<-chan Message, func(), error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	canonical := filepath.Clean(absPath)
	if buffer <= 0 {
		buffer = 128
	}

	for {
		if err := ctx.Err(); err != nil {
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
			if m.live == nil {
				m.live = make(map[*Tailer]struct{})
			}
			m.live[created] = struct{}{}
			tailer = created
			go func(t *Tailer) {
				defer func() {
					m.mu.Lock()
					delete(m.live, t)
					m.mu.Unlock()
				}()
				t.run()
			}(created)
		}
		// 释放全局 Manager.mu 后再执行磁盘补读与 fsnotify 初始化等待，避免阻塞其他日志订阅与 onStop。
		m.mu.Unlock()

		ch, unsubscribe, stopped := tailer.subscribe(ctx, startCursor, buffer, fileID)
		if stopped {
			continue
		}
		tailer.stop()
		select {
		case <-tailer.ready:
		case <-tailer.done:
		case <-ctx.Done():
			unsubscribe()
			return nil, nil, ctx.Err()
		}
		return ch, unsubscribe, nil
	}
}

// Close 停止并等待所有活跃 tailer 退出，释放全部 fsnotify 句柄和协程。
func (m *Manager) Close() {
	m.mu.Lock()
	active := make([]*Tailer, 0, len(m.tailers))
	for _, tailer := range m.tailers {
		active = append(active, tailer)
	}
	clear(m.tailers)
	live := make([]*Tailer, 0, len(m.live))
	for tailer := range m.live {
		live = append(live, tailer)
	}
	m.mu.Unlock()

	for _, tailer := range active {
		tailer.forceStop()
	}
	for _, tailer := range live {
		<-tailer.exited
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
	path                 string
	done                 chan struct{}
	ready                chan struct{}
	exited               chan struct{}
	stopOnce             sync.Once
	onStopOnce           sync.Once
	onStop               func()
	watcher              atomic.Pointer[fsnotify.Watcher]
	newWatcher           func() (*fsnotify.Watcher, error)
	safetyPollInterval   time.Duration
	fallbackPollInterval time.Duration
	rotateGraceDuration  time.Duration

	readMu   sync.Mutex
	mu       sync.Mutex
	subs     map[*subscriber]struct{}
	cursor   int64
	leftover []byte
	fileID   string
}

func newTailer(path string, startCursor int64, onStop func()) *Tailer {
	return &Tailer{
		path:                 filepath.Clean(path),
		done:                 make(chan struct{}),
		ready:                make(chan struct{}),
		exited:               make(chan struct{}),
		onStop:               onStop,
		newWatcher:           newFSWatcher,
		safetyPollInterval:   safetyPollInterval,
		fallbackPollInterval: fallbackPollInterval,
		rotateGraceDuration:  rotateGraceDuration,
		subs:                 make(map[*subscriber]struct{}),
		cursor:               startCursor,
	}
}

func (t *Tailer) subscribe(ctx context.Context, startCursor int64, buffer int, fileID string) (<-chan Message, func(), bool) {
	sub := &subscriber{ch: make(chan Message, buffer), cursor: startCursor, fileID: fileID}
	if t.sendCatchUpWithStatus(sub, startCursor, true) {
		return nil, nil, true
	}

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			t.unsubscribe(sub)
		})
	}
	stopAfterFunc := context.AfterFunc(ctx, unsub)
	unsubscribe := func() {
		stopAfterFunc()
		unsub()
	}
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
	t.runOnStop()
	if stopped {
		t.closeWatcher()
	}
}

func (t *Tailer) forceStop() {
	t.mu.Lock()
	for sub := range t.subs {
		delete(t.subs, sub)
		sub.close()
	}
	stopped := false
	t.stopOnce.Do(func() {
		close(t.done)
		stopped = true
	})
	t.mu.Unlock()
	t.runOnStop()
	if stopped {
		t.closeWatcher()
	}
}

func (t *Tailer) runOnStop() {
	if t.onStop == nil {
		return
	}
	t.onStopOnce.Do(t.onStop)
}

// closeWatcher 在无锁状态下释放 fsnotify 监听句柄，禁止持任何互斥锁调用 Close。
func (t *Tailer) closeWatcher() {
	if w := t.watcher.Swap(nil); w != nil {
		_ = w.Close()
	}
}

func (t *Tailer) setupWatcher() (<-chan fsnotify.Event, <-chan error) {
	createWatcher := t.newWatcher
	if createWatcher == nil {
		createWatcher = fsnotify.NewWatcher
	}
	w, err := createWatcher()
	if err != nil {
		return nil, nil
	}
	// 监听父目录而非单文件，确保覆盖日志轮转、重建、改名和截断场景。
	if err := w.Add(filepath.Dir(t.path)); err != nil {
		_ = w.Close()
		return nil, nil
	}
	select {
	case <-t.done:
		_ = w.Close()
		return nil, nil
	default:
	}
	t.watcher.Store(w)
	select {
	case <-t.done:
		t.closeWatcher()
		return nil, nil
	default:
	}
	return w.Events, w.Errors
}

func (t *Tailer) run() {
	defer close(t.exited)
	defer t.runOnStop()
	defer t.closeWatcher()

	safetyInterval := t.safetyPollInterval
	if safetyInterval <= 0 {
		safetyInterval = defaultSafetyPollInterval
	}
	fallbackInterval := t.fallbackPollInterval
	if fallbackInterval <= 0 {
		fallbackInterval = defaultFallbackPollInterval
	}
	eventsCh, errorsCh := t.setupWatcher()
	pollInterval := safetyInterval
	if eventsCh == nil {
		pollInterval = fallbackInterval
	}
	// 监听就绪后补读一次，覆盖订阅打开文件与目录监听生效之间的增量写入。
	t.readAvailable()
	close(t.ready)

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var rotateTimer *time.Timer
	var rotateTimerCh <-chan time.Time
	defer func() {
		if rotateTimer != nil {
			rotateTimer.Stop()
		}
	}()

	fallbackToPolling := func() {
		t.closeWatcher()
		eventsCh = nil
		errorsCh = nil
		ticker.Reset(fallbackInterval)
		t.readAvailable()
	}

	for {
		select {
		case <-t.done:
			return
		case event, ok := <-eventsCh:
			if !ok {
				select {
				case <-t.done:
					return
				default:
				}
				fallbackToPolling()
				continue
			}
			t.handleWatchEvent(event, eventsCh, &rotateTimer, &rotateTimerCh)
		case err, ok := <-errorsCh:
			if !ok {
				select {
				case <-t.done:
					return
				default:
				}
				fallbackToPolling()
				continue
			}
			if err != nil {
				t.readAvailable()
			}
		case <-rotateTimerCh:
			rotateTimerCh = nil
			t.readAvailable()
		case <-ticker.C:
			t.readAvailable()
		}
	}
}

func (t *Tailer) handleWatchEvent(event fsnotify.Event, eventsCh <-chan fsnotify.Event, rotateTimer **time.Timer, rotateTimerCh *<-chan time.Time) {
	if !isTargetEvent(event.Name, t.path) {
		return
	}
	graceDuration := t.rotateGraceDuration
	if graceDuration <= 0 {
		graceDuration = defaultRotateGraceDuration
	}
	if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) || event.Has(fsnotify.Chmod) {
		stopRotateTimer(rotateTimer, rotateTimerCh)
		// 合并已排队的目标文件事件，减少高频写入下的重复打开与 stat。
		pendingRotate := false
		for range 128 {
			select {
			case next, ok := <-eventsCh:
				if !ok {
					goto flush
				}
				if !isTargetEvent(next.Name, t.path) {
					continue
				}
				if next.Has(fsnotify.Write) || next.Has(fsnotify.Create) || next.Has(fsnotify.Chmod) {
					pendingRotate = false
				} else if next.Has(fsnotify.Rename) || next.Has(fsnotify.Remove) {
					pendingRotate = true
				}
			default:
				goto flush
			}
		}
	flush:
		t.readAvailable()
		if pendingRotate {
			armRotateTimer(rotateTimer, rotateTimerCh, graceDuration)
		}
		return
	}
	if event.Has(fsnotify.Rename) || event.Has(fsnotify.Remove) {
		// 轮转常表现为 Rename/Remove 紧随 Create；短暂宽限可优先识别为 log_file_rotated，真实删除则随后报 log_file_missing。
		armRotateTimer(rotateTimer, rotateTimerCh, graceDuration)
	}
}

func isTargetEvent(eventName, targetPath string) bool {
	if eventName == "" {
		return false
	}
	cleanEvent := filepath.Clean(eventName)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(cleanEvent, targetPath)
	}
	return cleanEvent == targetPath
}

func stopRotateTimer(timer **time.Timer, ch *<-chan time.Time) {
	if *timer != nil {
		(*timer).Stop()
	}
	*ch = nil
}

func armRotateTimer(timer **time.Timer, ch *<-chan time.Time, d time.Duration) {
	if *timer == nil {
		*timer = time.NewTimer(d)
	} else {
		(*timer).Reset(d)
	}
	*ch = (*timer).C
}

func (t *Tailer) readAvailable() {
	t.readMu.Lock()
	defer t.readMu.Unlock()

	select {
	case <-t.done:
		return
	default:
	}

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
	select {
	case <-t.done:
		t.mu.Unlock()
		return
	default:
	}
	cursor := t.cursor
	leftover := t.leftover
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

	if stat.Size() == cursor {
		return
	}
	if _, err := file.Seek(cursor, io.SeekStart); err != nil {
		t.broadcast(Message{Type: "error", Reason: err.Error()})
		return
	}

	reader := bufio.NewReader(file)
	batch := make([]Message, 0, 16)
	dirty := false

	flushBatch := func() {
		if !dirty && len(batch) == 0 {
			return
		}
		t.commitAndBroadcast(cursor, leftover, batch)
		batch = batch[:0]
		dirty = false
	}

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			cursor += int64(len(line))
			dirty = true
			if line[len(line)-1] == '\n' {
				content := append(leftover, line[:len(line)-1]...)
				leftover = nil
				entry := ParseLine(string(content))
				entry.Cursor = cursor
				batch = append(batch, Message{Type: "log_append", Entry: entry, Cursor: cursor})
				if len(batch) >= broadcastBatchLimit {
					flushBatch()
				}
			} else {
				leftover = append(leftover, line...)
			}
		}
		if readErr == io.EOF {
			flushBatch()
			return
		}
		if readErr != nil {
			flushBatch()
			t.broadcast(Message{Type: "error", Reason: readErr.Error()})
			return
		}
	}
}

func (t *Tailer) commitAndBroadcast(cursor int64, leftover []byte, batch []Message) {
	t.mu.Lock()
	t.cursor = cursor
	t.leftover = leftover
	dropped := false
	for _, msg := range batch {
		for sub := range t.subs {
			if !sub.send(msg) {
				sub.resync("subscriber_queue_full")
				delete(t.subs, sub)
				sub.close()
				dropped = true
			}
		}
	}
	empty := len(t.subs) == 0
	t.mu.Unlock()
	if dropped && empty {
		t.stop()
	}
}

func (t *Tailer) broadcast(msg Message) {
	t.mu.Lock()
	dropped := false
	for sub := range t.subs {
		if !sub.send(msg) {
			sub.resync("subscriber_queue_full")
			delete(t.subs, sub)
			sub.close()
			dropped = true
		}
	}
	empty := len(t.subs) == 0
	t.mu.Unlock()
	if dropped && empty {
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
