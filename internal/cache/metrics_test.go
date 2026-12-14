package cache

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"devflow/internal/metrics"

	"github.com/redis/go-redis/v9"
)

type fakeRedisServer struct {
	mu       sync.Mutex
	failCmds map[string]bool
	exists   int64
	getVal   string
	getNil   bool
	zsetResp []string
	smembers []string
	conns    []net.Conn
	wg       sync.WaitGroup
}

func startFakeRedis(t *testing.T) *fakeRedisServer {
	t.Helper()
	srv := &fakeRedisServer{
		failCmds: make(map[string]bool),
		getVal:   "3",
	}
	t.Cleanup(srv.close)
	return srv
}

func (s *fakeRedisServer) dial(context.Context, string, string) (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	s.mu.Lock()
	s.conns = append(s.conns, serverConn)
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer serverConn.Close()
		s.handleConn(serverConn)
	}()
	return clientConn, nil
}

func (s *fakeRedisServer) setFail(cmd string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fail {
		s.failCmds[strings.ToUpper(cmd)] = true
		return
	}
	delete(s.failCmds, strings.ToUpper(cmd))
}

func (s *fakeRedisServer) close() {
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *fakeRedisServer) handleConn(conn net.Conn) {
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	inTx := false
	var txCmds [][]string

	for {
		args, err := readRESPCommand(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return
			}
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		if cmd == "MULTI" {
			inTx = true
			txCmds = nil
			_, _ = writer.WriteString("+OK\r\n")
			_ = writer.Flush()
			continue
		}
		if cmd == "EXEC" && inTx {
			inTx = false
			if s.shouldFail("EXEC") {
				_, _ = writer.WriteString("-ERR injected exec failure\r\n")
				_ = writer.Flush()
				continue
			}
			_, _ = fmt.Fprintf(writer, "*%d\r\n", len(txCmds))
			for _, queued := range txCmds {
				_, _ = writer.WriteString(s.execSingle(queued))
			}
			txCmds = nil
			_ = writer.Flush()
			continue
		}
		if inTx {
			txCmds = append(txCmds, args)
			_, _ = writer.WriteString("+QUEUED\r\n")
			_ = writer.Flush()
			continue
		}

		_, _ = writer.WriteString(s.execSingle(args))
		_ = writer.Flush()
	}
}

func (s *fakeRedisServer) shouldFail(cmd string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failCmds[cmd]
}

func (s *fakeRedisServer) execSingle(args []string) string {
	cmd := strings.ToUpper(args[0])

	s.mu.Lock()
	fail := s.failCmds[cmd]
	exists := s.exists
	getVal := s.getVal
	getNil := s.getNil
	zsetResp := append([]string(nil), s.zsetResp...)
	smembers := append([]string(nil), s.smembers...)
	s.mu.Unlock()

	if fail {
		return fmt.Sprintf("-ERR injected %s failure\r\n", cmd)
	}

	switch cmd {
	case "HELLO":
		return "-ERR unknown command 'HELLO'\r\n"
	case "PING":
		return "+PONG\r\n"
	case "CLIENT", "SET", "EXPIRE", "ZREMRANGEBYRANK":
		return "+OK\r\n"
	case "DEL", "ZADD", "ZREM", "SADD", "EVAL":
		return ":1\r\n"
	case "EXISTS":
		return fmt.Sprintf(":%d\r\n", exists)
	case "GET":
		if getNil {
			return "$-1\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(getVal), getVal)
	case "ZREVRANGE":
		return formatBulkArray(zsetResp)
	case "SMEMBERS":
		return formatBulkArray(smembers)
	default:
		return "+OK\r\n"
	}
}

func formatBulkArray(items []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(items))
	for _, item := range items {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(item), item)
	}
	return b.String()
}

func readRESPCommand(reader *bufio.Reader) ([]string, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, nil
	}
	if line[0] != '*' {
		return strings.Fields(line), nil
	}
	count, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, count)
	for i := 0; i < count; i++ {
		lenLine, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		lenLine = strings.TrimRight(lenLine, "\r\n")
		if len(lenLine) == 0 || lenLine[0] != '$' {
			return nil, fmt.Errorf("unexpected bulk header %q", lenLine)
		}
		size, err := strconv.Atoi(lenLine[1:])
		if err != nil {
			return nil, err
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(reader, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
}

func newTestRedisClient(t *testing.T, srv *fakeRedisServer) *redis.Client {
	t.Helper()
	client := redis.NewClient(&redis.Options{
		Addr:       "fake-redis:6379",
		Dialer:     srv.dial,
		MaxRetries: 0,
	})
	t.Cleanup(func() {
		_ = client.Close()
	})
	return client
}

func assertCacheDelta(t *testing.T, op, result string, want float64, fn func()) {
	t.Helper()
	m := metrics.Default()
	before := m.CacheOpCount(op, result)
	fn()
	after := m.CacheOpCount(op, result)
	if got := after - before; got != want {
		t.Fatalf("cache_ops_total{op=%q,result=%q} delta = %v, want %v", op, result, got, want)
	}
}

func TestCacheMetricsNilClientsDoNotRecord(t *testing.T) {
	ctx := context.Background()
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultMiss, 0, func() {
		_, _, _ = NewNotificationCounter(nil).Get(ctx, 1)
		_, _, _ = NewHotPostStore(nil).List(ctx, nil, 10)
		_, _, _ = NewFeedInboxStore(nil).PostIDs(ctx, 1, nil, 10)
		_, _ = NewFeedInboxStore(nil).Exists(ctx, 1)
		_, _, _ = NewFollowRelationStore(nil).FollowingIDs(ctx, 1)
	})
	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultOK, 0, func() {
		_ = NewNotificationCounter(nil).Set(ctx, 1, 2)
		_ = NewNotificationCounter(nil).IncrementIfExists(ctx, 1)
		_ = NewHotPostStore(nil).SetScore(ctx, 1, 10)
		_ = NewFeedInboxStore(nil).AddPost(ctx, 1, 2, time.Now())
		_ = NewFollowRelationStore(nil).SetFollowingIDs(ctx, 1, []uint64{2})
	})
	assertCacheDelta(t, metrics.CacheOpDel, metrics.CacheResultOK, 0, func() {
		_ = NewNotificationCounter(nil).Delete(ctx, 1)
		_ = NewFeedInboxStore(nil).Delete(ctx, 1)
		_ = NewFeedInboxStore(nil).RemovePosts(ctx, 1, []uint64{2})
		_ = NewFollowRelationStore(nil).RemoveFollow(ctx, 1, 2)
	})
}

func TestNotificationCounterMetrics(t *testing.T) {
	srv := startFakeRedis(t)
	client := newTestRedisClient(t, srv)
	counter := NewNotificationCounter(client)
	ctx := context.Background()

	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultHit, 1, func() {
		count, hit, err := counter.Get(ctx, 1)
		if err != nil || !hit || count != 3 {
			t.Fatalf("Get() = (%d, %v, %v), want (3, true, nil)", count, hit, err)
		}
	})

	srv.mu.Lock()
	srv.getNil = true
	srv.mu.Unlock()
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultMiss, 1, func() {
		_, hit, err := counter.Get(ctx, 1)
		if err != nil || hit {
			t.Fatalf("Get(nil) = (_, %v, %v), want (false, nil)", hit, err)
		}
	})

	srv.setFail("GET", true)
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultError, 1, func() {
		if _, _, err := counter.Get(ctx, 1); err == nil {
			t.Fatal("Get() error = nil, want error")
		}
	})
	srv.setFail("GET", false)

	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultOK, 2, func() {
		if err := counter.Set(ctx, 1, 5); err != nil {
			t.Fatalf("Set() error = %v", err)
		}
		if err := counter.IncrementIfExists(ctx, 1); err != nil {
			t.Fatalf("IncrementIfExists() error = %v", err)
		}
	})

	srv.setFail("SET", true)
	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultError, 1, func() {
		if err := counter.Set(ctx, 1, 5); err == nil {
			t.Fatal("Set() error = nil, want error")
		}
	})
	srv.setFail("SET", false)

	assertCacheDelta(t, metrics.CacheOpDel, metrics.CacheResultOK, 1, func() {
		if err := counter.Delete(ctx, 1); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}
	})

	srv.setFail("DEL", true)
	assertCacheDelta(t, metrics.CacheOpDel, metrics.CacheResultError, 1, func() {
		if err := counter.Delete(ctx, 1); err == nil {
			t.Fatal("Delete() error = nil, want error")
		}
	})
}

func TestHotPostFeedInboxAndFollowStoreMetrics(t *testing.T) {
	srv := startFakeRedis(t)
	client := newTestRedisClient(t, srv)
	ctx := context.Background()

	hot := NewHotPostStore(client)
	inbox := NewFeedInboxStore(client)
	follow := NewFollowRelationStore(client)

	// Misses when EXISTS == 0
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultMiss, 4, func() {
		_, _, _ = hot.List(ctx, nil, 10)
		_, _, _ = inbox.PostIDs(ctx, 1, nil, 10)
		_, _ = inbox.Exists(ctx, 1)
		_, _, _ = follow.FollowingIDs(ctx, 1)
	})

	// Hits when EXISTS == 1
	srv.mu.Lock()
	srv.exists = 1
	srv.zsetResp = []string{"11", "42"}
	srv.smembers = []string{"0", "2"}
	srv.mu.Unlock()
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultHit, 4, func() {
		items, ok, err := hot.List(ctx, nil, 10)
		if err != nil || !ok || len(items) != 1 {
			t.Fatalf("hot.List() = (%v, %v, %v)", items, ok, err)
		}
		ids, ok, err := inbox.PostIDs(ctx, 1, nil, 10)
		if err != nil || !ok || len(ids) != 1 {
			t.Fatalf("inbox.PostIDs() = (%v, %v, %v)", ids, ok, err)
		}
		exists, err := inbox.Exists(ctx, 1)
		if err != nil || !exists {
			t.Fatalf("inbox.Exists() = (%v, %v)", exists, err)
		}
		following, ok, err := follow.FollowingIDs(ctx, 1)
		if err != nil || !ok || len(following) != 1 {
			t.Fatalf("follow.FollowingIDs() = (%v, %v, %v)", following, ok, err)
		}
	})

	// Get error when EXISTS fails
	srv.setFail("EXISTS", true)
	assertCacheDelta(t, metrics.CacheOpGet, metrics.CacheResultError, 4, func() {
		_, _, _ = hot.List(ctx, nil, 10)
		_, _, _ = inbox.PostIDs(ctx, 1, nil, 10)
		_, _ = inbox.Exists(ctx, 1)
		_, _, _ = follow.FollowerIDs(ctx, 1)
	})
	srv.setFail("EXISTS", false)

	// AddPost delegates to AddPosts -> must increment set/ok exactly once (not twice).
	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultOK, 1, func() {
		if err := inbox.AddPost(ctx, 1, 99, time.Now()); err != nil {
			t.Fatalf("inbox.AddPost() error = %v", err)
		}
	})

	// Other set operations
	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultOK, 4, func() {
		_ = hot.SetScore(ctx, 1, 10)
		_ = hot.Rebuild(ctx, []HotPostItem{{PostID: 1, Score: 10}})
		_ = inbox.Rebuild(ctx, 1, []FeedInboxItem{{PostID: 1, CreatedAt: time.Now()}})
		_ = follow.SetFollowingIDs(ctx, 1, []uint64{2})
	})

	srv.setFail("EXEC", true)
	assertCacheDelta(t, metrics.CacheOpSet, metrics.CacheResultError, 3, func() {
		_ = hot.Rebuild(ctx, []HotPostItem{{PostID: 1, Score: 10}})
		_ = inbox.Rebuild(ctx, 1, []FeedInboxItem{{PostID: 1, CreatedAt: time.Now()}})
		_ = follow.SetFollowerIDs(ctx, 1, []uint64{2})
	})
	srv.setFail("EXEC", false)

	// Delete operations
	assertCacheDelta(t, metrics.CacheOpDel, metrics.CacheResultOK, 3, func() {
		_ = inbox.Delete(ctx, 1)
		_ = inbox.RemovePosts(ctx, 1, []uint64{11})
		_ = follow.AddFollow(ctx, 1, 2)
	})

	srv.setFail("DEL", true)
	assertCacheDelta(t, metrics.CacheOpDel, metrics.CacheResultError, 2, func() {
		_ = inbox.Delete(ctx, 1)
		_ = follow.RemoveFollow(ctx, 1, 2)
	})
}
