package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jasminedavis999/termstream"
)

type sessionManager struct {
	logger          *log.Logger
	codexPath       string
	defaultUser     string
	currentUser     string
	scrollbackLimit int

	mu       sync.RWMutex
	order    []string
	sessions map[string]*codexSession
}

type sessionInfo struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Dir       string    `json:"dir"`
	User      string    `json:"user"`
	AsRoot    bool      `json:"as_root"`
	Running   bool      `json:"running"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	ExitError string    `json:"exit_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type codexSession struct {
	id     string
	title  string
	dir    string
	user   string
	asRoot bool

	createdAt time.Time

	session termstream.Session
	buffer  *scrollBuffer

	mu        sync.RWMutex
	updatedAt time.Time
	running   bool
	exitCode  *int
	exitError string
	closing   bool
	clients   map[*wsClient]struct{}
}

type launchSpec struct {
	Command string
	Args    []string
	User    string
	AsRoot  bool
}

type clientMessage struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Rows uint16 `json:"rows,omitempty"`
	Cols uint16 `json:"cols,omitempty"`
}

type serverMessage struct {
	Type      string `json:"type"`
	Data      string `json:"data,omitempty"`
	Running   *bool  `json:"running,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	ExitError string `json:"exit_error,omitempty"`
}

type wsFrame struct {
	kind int
	data []byte
}

type wsClient struct {
	conn      *websocket.Conn
	sendQueue chan wsFrame
	done      chan struct{}
	closeOnce sync.Once
}

type scrollBuffer struct {
	limit int
	data  []byte
}

func newSessionManager(logger *log.Logger, codexPath, defaultUser string, scrollbackLimit int) *sessionManager {
	return &sessionManager{
		logger:          logger,
		codexPath:       codexPath,
		defaultUser:     defaultUser,
		currentUser:     resolveCurrentUser(),
		scrollbackLimit: scrollbackLimit,
		sessions:        make(map[string]*codexSession),
	}
}

func (m *sessionManager) Create(dir string, requestedRoot bool) (sessionInfo, error) {
	launch, err := m.buildLaunchSpec(dir, requestedRoot)
	if err != nil {
		return sessionInfo{}, err
	}

	id := randomID()
	now := time.Now().UTC()

	session, err := termstream.NewProcessSession(termstream.Options{
		Command: launch.Command,
		Args:    launch.Args,
		Dir:     dir,
		Env: []string{
			"TERM_PROGRAM=codex-web",
			"CODEX_WEB=1",
			"CODEX_WEB_SESSION_ID=" + id,
		},
	})
	if err != nil {
		return sessionInfo{}, err
	}

	runtime := &codexSession{
		id:        id,
		title:     sessionTitle(dir),
		dir:       dir,
		user:      launch.User,
		asRoot:    launch.AsRoot,
		createdAt: now,
		updatedAt: now,
		running:   true,
		session:   session,
		buffer:    newScrollBuffer(m.scrollbackLimit),
		clients:   make(map[*wsClient]struct{}),
	}

	m.mu.Lock()
	m.order = append(m.order, id)
	m.sessions[id] = runtime
	m.mu.Unlock()

	go runtime.streamOutput(m.logger)
	go runtime.waitForExit(m.logger)

	return runtime.Info(), nil
}

func (m *sessionManager) List() []sessionInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	items := make([]sessionInfo, 0, len(m.order))
	for _, id := range m.order {
		session, ok := m.sessions[id]
		if !ok {
			continue
		}

		items = append(items, session.Info())
	}

	return items
}

func (m *sessionManager) Get(id string) (*codexSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	session, ok := m.sessions[id]
	return session, ok
}

func (m *sessionManager) Remove(id string) bool {
	m.mu.Lock()
	session, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
		m.order = removeSessionID(m.order, id)
	}
	m.mu.Unlock()

	if !ok {
		return false
	}

	session.Terminate()
	return true
}

func (m *sessionManager) buildLaunchSpec(dir string, requestedRoot bool) (launchSpec, error) {
	baseArgs := []string{"-C", dir}
	currentIsRoot := os.Geteuid() == 0

	if requestedRoot {
		if currentIsRoot {
			return launchSpec{
				Command: m.codexPath,
				Args:    baseArgs,
				User:    "root",
				AsRoot:  true,
			}, nil
		}

		sudoPath, err := exec.LookPath("sudo")
		if err != nil {
			return launchSpec{}, err
		}

		return launchSpec{
			Command: sudoPath,
			Args:    []string{"-H", "-u", "root", "--", m.codexPath, "-C", dir},
			User:    "root",
			AsRoot:  true,
		}, nil
	}

	if currentIsRoot && m.defaultUser != "" {
		sudoPath, err := exec.LookPath("sudo")
		if err != nil {
			return launchSpec{}, err
		}

		return launchSpec{
			Command: sudoPath,
			Args:    []string{"-H", "-u", m.defaultUser, "--", m.codexPath, "-C", dir},
			User:    m.defaultUser,
			AsRoot:  false,
		}, nil
	}

	userName := m.currentUser
	if userName == "" {
		if currentIsRoot {
			userName = "root"
		} else {
			userName = strconv.Itoa(os.Geteuid())
		}
	}

	return launchSpec{
		Command: m.codexPath,
		Args:    baseArgs,
		User:    userName,
		AsRoot:  currentIsRoot && userName == "root",
	}, nil
}

func (s *codexSession) Info() sessionInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return sessionInfo{
		ID:        s.id,
		Title:     s.title,
		Dir:       s.dir,
		User:      s.user,
		AsRoot:    s.asRoot,
		Running:   s.running,
		ExitCode:  cloneIntPtr(s.exitCode),
		ExitError: s.exitError,
		CreatedAt: s.createdAt,
		UpdatedAt: s.updatedAt,
	}
}

func (s *codexSession) Attach(conn *websocket.Conn, logger *log.Logger) {
	client := newWSClient(conn)
	go client.writeLoop()

	defer func() {
		s.unregisterClient(client)
		client.close()
	}()

	if !s.registerClient(client) {
		return
	}

	conn.SetReadLimit(1 << 20)

	for {
		messageType, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}

		switch messageType {
		case websocket.TextMessage:
			if err := s.handleClientMessage(payload); err != nil {
				logger.Printf("session %s: invalid client message: %v", s.id, err)
			}
		case websocket.BinaryMessage:
			if len(payload) == 0 {
				continue
			}

			if err := s.writeInput(payload); err != nil {
				return
			}
		}
	}
}

func (s *codexSession) Terminate() {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}

	s.closing = true
	clients := s.clientsSliceLocked()
	s.clients = make(map[*wsClient]struct{})
	s.mu.Unlock()

	for _, client := range clients {
		client.close()
	}

	_ = s.session.Close()
}

func (s *codexSession) streamOutput(logger *log.Logger) {
	buffer := make([]byte, 4096)

	for {
		n, err := s.session.Read(buffer)
		if n > 0 {
			chunk := append([]byte(nil), buffer[:n]...)
			s.appendOutput(chunk)
		}

		if err == nil {
			continue
		}

		if !isExpectedSessionClose(err) {
			logger.Printf("session %s: read failed: %v", s.id, err)
		}

		return
	}
}

func (s *codexSession) waitForExit(logger *log.Logger) {
	err := s.session.Wait()
	exitCode, exitError := exitDetails(err)

	s.mu.Lock()
	s.updatedAt = time.Now().UTC()
	s.running = false
	s.exitCode = exitCode
	s.exitError = exitError
	closing := s.closing
	state := s.stateMessageLocked()
	clients := s.clientsSliceLocked()
	s.mu.Unlock()

	if closing {
		return
	}

	if exitError != "" {
		logger.Printf("session %s exited: %s", s.id, exitError)
	}

	for _, client := range clients {
		if !client.enqueueJSON(state) {
			s.unregisterClient(client)
		}
	}
}

func (s *codexSession) registerClient(client *wsClient) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !client.enqueueJSON(serverMessage{
		Type: "snapshot",
		Data: base64.StdEncoding.EncodeToString(s.buffer.Snapshot()),
	}) {
		return false
	}

	if !client.enqueueJSON(s.stateMessageLocked()) {
		return false
	}

	s.clients[client] = struct{}{}
	return true
}

func (s *codexSession) unregisterClient(client *wsClient) {
	s.mu.Lock()
	delete(s.clients, client)
	s.mu.Unlock()
}

func (s *codexSession) appendOutput(chunk []byte) {
	s.mu.Lock()
	s.buffer.Append(chunk)
	s.updatedAt = time.Now().UTC()
	clients := s.clientsSliceLocked()
	s.mu.Unlock()

	for _, client := range clients {
		if !client.enqueueBinary(chunk) {
			s.unregisterClient(client)
		}
	}
}

func (s *codexSession) handleClientMessage(payload []byte) error {
	var message clientMessage
	if err := json.Unmarshal(payload, &message); err != nil {
		return err
	}

	switch message.Type {
	case "input":
		if message.Data == "" {
			return nil
		}

		return s.writeInput([]byte(message.Data))
	case "resize":
		if !s.isRunning() {
			return nil
		}

		return s.session.Resize(message.Rows, message.Cols)
	default:
		return errors.New("unsupported message type")
	}
}

func (s *codexSession) writeInput(payload []byte) error {
	if !s.isRunning() {
		return nil
	}

	_, err := s.session.Write(payload)
	return err
}

func (s *codexSession) isRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

func (s *codexSession) stateMessageLocked() serverMessage {
	return serverMessage{
		Type:      "state",
		Running:   boolPtr(s.running),
		ExitCode:  cloneIntPtr(s.exitCode),
		ExitError: s.exitError,
	}
}

func (s *codexSession) clientsSliceLocked() []*wsClient {
	clients := make([]*wsClient, 0, len(s.clients))
	for client := range s.clients {
		clients = append(clients, client)
	}

	return clients
}

func newWSClient(conn *websocket.Conn) *wsClient {
	return &wsClient{
		conn:      conn,
		sendQueue: make(chan wsFrame, 256),
		done:      make(chan struct{}),
	}
}

func (c *wsClient) writeLoop() {
	for {
		select {
		case frame := <-c.sendQueue:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(frame.kind, frame.data); err != nil {
				c.close()
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *wsClient) enqueueJSON(message serverMessage) bool {
	payload, err := json.Marshal(message)
	if err != nil {
		return false
	}

	return c.enqueue(wsFrame{
		kind: websocket.TextMessage,
		data: payload,
	})
}

func (c *wsClient) enqueueBinary(payload []byte) bool {
	return c.enqueue(wsFrame{
		kind: websocket.BinaryMessage,
		data: payload,
	})
}

func (c *wsClient) enqueue(frame wsFrame) bool {
	select {
	case <-c.done:
		return false
	default:
	}

	select {
	case c.sendQueue <- frame:
		return true
	case <-c.done:
		return false
	default:
		c.close()
		return false
	}
}

func (c *wsClient) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

func newScrollBuffer(limit int) *scrollBuffer {
	return &scrollBuffer{
		limit: limit,
	}
}

func (b *scrollBuffer) Append(chunk []byte) {
	if b.limit <= 0 || len(chunk) == 0 {
		return
	}

	if len(chunk) >= b.limit {
		b.data = append(b.data[:0], chunk[len(chunk)-b.limit:]...)
		return
	}

	overflow := len(b.data) + len(chunk) - b.limit
	if overflow > 0 {
		copy(b.data, b.data[overflow:])
		b.data = b.data[:len(b.data)-overflow]
	}

	b.data = append(b.data, chunk...)
}

func (b *scrollBuffer) Snapshot() []byte {
	return append([]byte(nil), b.data...)
}

func exitDetails(err error) (*int, string) {
	if err == nil {
		code := 0
		return &code, ""
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		return &code, exitErr.Error()
	}

	return nil, err.Error()
}

func sessionTitle(dir string) string {
	if dir == string(os.PathSeparator) {
		return dir
	}

	base := filepath.Base(dir)
	if base == "." || base == string(os.PathSeparator) || base == "" {
		return dir
	}

	return base
}

func randomID() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}

	return hex.EncodeToString(raw[:])
}

func removeSessionID(ids []string, id string) []string {
	for index, current := range ids {
		if current != id {
			continue
		}

		return append(ids[:index], ids[index+1:]...)
	}

	return ids
}

func resolveCurrentUser() string {
	current, err := user.Current()
	if err == nil && strings.TrimSpace(current.Username) != "" {
		return current.Username
	}

	if envUser := strings.TrimSpace(os.Getenv("USER")); envUser != "" {
		return envUser
	}

	if os.Geteuid() == 0 {
		return "root"
	}

	return ""
}

func isExpectedSessionClose(err error) bool {
	if err == nil {
		return true
	}

	if errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
		return true
	}

	return strings.Contains(err.Error(), "input/output error")
}

func boolPtr(value bool) *bool {
	copy := value
	return &copy
}

func cloneIntPtr(value *int) *int {
	if value == nil {
		return nil
	}

	copy := *value
	return &copy
}
