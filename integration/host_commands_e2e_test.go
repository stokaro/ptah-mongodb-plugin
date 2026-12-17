//go:build integration

package integration_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/ptah-mongodb-plugin/internal/testcheck"
)

// connectionCommands are the commands a driver sends to open, authenticate,
// monitor and close a connection. How many it sends depends on how many
// connections it opens and how long a command runs, so the counts below
// leave them out and the log reports them apart.
var connectionCommands = []string{"hello", "isMaster", "ismaster", "saslStart", "saslContinue", "endSessions"}

// lockCheck is the read of the lock collection that checks a lock is still
// held.
const lockCheck = "find ptah.locks"

// commandFixture is the schema the command counts are measured on: n
// collections with a validator, each with two indexes besides _id.
func commandFixture(n int) string {
	var schema strings.Builder
	for i := range n {
		fmt.Fprintf(&schema, `mongodb_collection "c%02d" {
  validator = <<-EOT
    {"$jsonSchema": {"bsonType": "object", "required": ["k"]}}
  EOT
}

mongodb_index "c%02d_k_1" {
  collection = "c%02d"
  unique     = true

  key {
    path = "k"
    kind = "ascending"
  }
}

mongodb_index "c%02d_at_-1" {
  collection = "c%02d"

  key {
    path = "at"
    kind = "descending"
  }
}

`, i, i, i, i, i)
	}
	return schema.String()
}

// commandDocuments is how many documents the backfill migration inserts.
const commandDocuments = 2000

// commandMigration inserts commandDocuments documents into c00 in one unit
// and backfills a field on all of them in batches of batch.
func commandMigration(batch int) string {
	documents := make([]string, 0, commandDocuments)
	for i := range commandDocuments {
		documents = append(documents, fmt.Sprintf(`{"_id": {"$numberInt": "%d"}, "k": {"$numberInt": "%d"}}`, i, i))
	}
	return migrationFile(
		`{"op": "insert", "collection": "c00", "documents": [`+strings.Join(documents, ", ")+`]}`,
		fmt.Sprintf(`{"op": "backfill", "collection": "c00", "filter": {"at": {"$exists": false}}, "update": {"$set": {"at": {"$numberInt": "1"}}}, "batchSize": {"$numberInt": "%d"}, "converges": true}`, batch),
	)
}

// TestHostCommandCounts measures the MongoDB commands each workflow sends,
// through the ptah binary and the provider it starts, as a reader runs them.
// A proxy between the provider and the server reads each request and counts
// its command by name. The counts are a property of the provider, not of the
// server: they hold on each line and topology, and docs/performance.md
// records them. Inspection sends one listCollections for up to 500
// collections and one listIndexes for each collection, so its commands grow
// with the collections and not with the documents; a backfill sends the same
// commands for each batch. The test checks both at two sizes of the fixture.
func TestHostCommandCounts(t *testing.T) {
	c := testcheck.New(t)
	live := liveServer(c)
	h := newCLI(c)
	proxy := startCommandProxy(c, live.uri)

	for _, size := range []struct {
		collections int
		empty       map[string]int
		create      map[string]int
		synced      map[string]int
	}{
		{
			collections: 10,
			empty:       map[string]int{"buildInfo": 2, "listCollections": 1},
			create: map[string]int{"buildInfo": 4, "listCollections": 22, "create": 10, "createIndexes": 20,
				"create ptah.locks": 1, "insert ptah.locks": 1, "delete ptah.locks": 1},
			synced: map[string]int{"buildInfo": 2, "listCollections": 1, "listIndexes": 10},
		},
		{
			collections: 40,
			empty:       map[string]int{"buildInfo": 2, "listCollections": 1},
			create: map[string]int{"buildInfo": 4, "listCollections": 82, "create": 40, "createIndexes": 80,
				"create ptah.locks": 1, "insert ptah.locks": 1, "delete ptah.locks": 1},
			synced: map[string]int{"buildInfo": 2, "listCollections": 1, "listIndexes": 40},
		},
	} {
		t.Run(fmt.Sprintf("%d collections", size.collections), func(t *testing.T) {
			c := testcheck.New(t)
			_, address := live.freshDatabase(c)
			through := proxy.address(c, address)
			h.write(c, "schema.hcl", commandFixture(size.collections))
			apply := append([]string{"schema", "apply", "--db-url", through, "--schema-file", h.path("schema.hcl"), "--tx-mode", "none"}, h.provider()...)

			got := []map[string]int{
				proxy.measure(c, h, "plan on an empty database", append(apply, "--dry-run")...),
				proxy.measure(c, h, "apply on an empty database", append(apply, "--auto-approve")...),
				proxy.measure(c, h, "plan on a synced database", append(apply, "--dry-run")...),
			}

			c.Assert(got, qt.DeepEquals, []map[string]int{size.empty, size.create, size.synced})
		})
	}

	for _, size := range []struct {
		batch int
		want  map[string]int
	}{
		{batch: 500, want: backfillCommands(4)},
		{batch: 250, want: backfillCommands(8)},
	} {
		t.Run(fmt.Sprintf("backfill in batches of %d", size.batch), func(t *testing.T) {
			c := testcheck.New(t)
			_, address := live.freshDatabase(c)
			through := proxy.address(c, address)
			h.write(c, "schema.hcl", commandFixture(1))
			h.write(c, "migrations/1767225600_fill.up.mongodb.json", commandMigration(size.batch))
			h.write(c, "migrations/1767225600_fill.down.mongodb.json", migrationFile(`{"op": "assert", "collection": "c00", "filter": {}, "expect": "exists"}`))
			c.Assert(h.run(c, "migrations", "hash", "--dir", h.path("migrations")).code, qt.Equals, 0)
			c.Assert(h.run(c, append([]string{"schema", "apply", "--db-url", address, "--schema-file", h.path("schema.hcl"), "--tx-mode", "none", "--auto-approve"}, h.provider()...)...).code, qt.Equals, 0)

			got := proxy.measure(c, h, fmt.Sprintf("migrations up, %d documents in batches of %d", commandDocuments, size.batch),
				append([]string{"migrations", "up", "--db-url", through, "--migrations-dir", h.path("migrations"), "--allow-destructive"}, h.provider()...)...)

			c.Assert(got, qt.DeepEquals, size.want)
		})
	}
}

// backfillCommands are the commands of the backfill migration when its
// backfill runs in batches. Each batch selects its _ids with a find, updates
// them with one update, counts with an aggregate whether any of them still
// matches the filter, since the backfill declares converges, and saves its
// progress in ptah.checkpoints; the last selection finds nothing, and one
// more aggregate counts what still matches the filter.
// Everything else is the same whatever the number of batches: the history,
// the lock, the checkpoint of each unit and the insert of the documents.
func backfillCommands(batches int) map[string]int {
	return map[string]int{
		"find": batches + 1, "update": batches, "update ptah.checkpoints": batches, "aggregate": batches + 1, "insert": 1,
		"buildInfo": 5, "listCollections": 26,
		"create ptah.history": 1, "find ptah.history": 19, "insert ptah.history": 1, "update ptah.history": 6,
		"insert ptah.locks": 1, "delete ptah.locks": 1,
		"create ptah.checkpoints": 1, "find ptah.checkpoints": 2, "insert ptah.checkpoints": 2, "delete ptah.checkpoints": 2,
	}
}

// commandProxy is a TCP proxy in front of the live server. It reads each
// request a client sends, counts its command by name, and passes the bytes
// on unchanged.
type commandProxy struct {
	listener net.Listener
	upstream string
	mu       sync.Mutex
	counts   map[string]int
	wg       sync.WaitGroup
}

// startCommandProxy starts a proxy to the first host of uri, and stops it
// when the test ends.
func startCommandProxy(c *qt.C, uri string) *commandProxy {
	c.Helper()
	parsed, err := url.Parse(uri)
	c.Assert(err, qt.IsNil)
	upstream, _, _ := strings.Cut(parsed.Host, ",")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	c.Assert(err, qt.IsNil)
	p := &commandProxy{listener: listener, upstream: upstream, counts: make(map[string]int)}
	p.wg.Go(p.accept)
	c.Cleanup(func() {
		_ = listener.Close()
		p.wg.Wait()
	})
	return p
}

// address returns address with the proxy as its only host. A direct
// connection keeps a replica set's driver on the proxy rather than on the
// hosts the server reports.
func (p *commandProxy) address(c *qt.C, address string) string {
	c.Helper()
	parsed, err := url.Parse(address)
	c.Assert(err, qt.IsNil)
	parsed.Host = p.listener.Addr().String()
	query := parsed.Query()
	query.Del("replicaSet")
	query.Set("directConnection", "true")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// measure runs ptah with args, which must succeed, and returns the commands
// it sent other than the connection commands. It logs every count and the
// time the command took.
func (p *commandProxy) measure(c *qt.C, h cli, workflow string, args ...string) map[string]int {
	c.Helper()
	p.take()
	started := time.Now()
	result := h.run(c, args...)
	elapsed := time.Since(started)
	c.Assert(result.code, qt.Equals, 0, qt.Commentf("%s", result.output()))
	all := p.take()
	counts := make(map[string]int)
	connection := make(map[string]int)
	total := 0
	for key, n := range all {
		total += n
		name, collection, _ := strings.Cut(key, " ")
		if slices.Contains(connectionCommands, name) {
			connection[name] += n
			continue
		}
		// A command on one of the provider's own collections is counted
		// apart; a command on a user collection is counted by name alone.
		if strings.HasPrefix(collection, "ptah.") {
			name = key
		}
		counts[name] += n
	}
	c.Logf("%s: %d commands in %s; operations %s; connection %s", workflow, total, elapsed.Round(time.Millisecond), formatCounts(counts), formatCounts(connection))
	// Besides the check before each unit, batch and history write, the host
	// asks for a lock check on a timer while a run holds the lock, so how many
	// it sends depends on how long the run takes. The log reports them.
	delete(counts, lockCheck)
	return counts
}

// take returns the counts so far and starts counting from zero.
func (p *commandProxy) take() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	counts := p.counts
	p.counts = make(map[string]int)
	return counts
}

func (p *commandProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.wg.Go(func() { p.serve(client) })
	}
}

// serve proxies one connection until either side closes it.
func (p *commandProxy) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	for {
		message, err := readMessage(client)
		if err != nil {
			return
		}
		p.count(commandName(message))
		if _, err := server.Write(message); err != nil {
			return
		}
	}
}

func (p *commandProxy) count(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counts[name]++
}

// readMessage reads one wire protocol message: its 16-byte header, whose
// first field is the message's length, and the rest.
func readMessage(conn net.Conn) ([]byte, error) {
	header := make([]byte, 16)
	if _, err := io.ReadFull(conn, header); err != nil {
		return nil, err
	}
	length := binary.LittleEndian.Uint32(header)
	if length < 16 || length > 64<<20 {
		return nil, errors.New("a wire message of an impossible length")
	}
	message := make([]byte, length)
	copy(message, header)
	_, err := io.ReadFull(conn, message[16:])
	return message, err
}

// The opcodes a driver sends a command in.
const (
	opQuery = 2004
	opMsg   = 2013
)

// commandName returns the command a request carries: the first key of its
// command document. An OP_MSG carries the document in its first section of
// kind 0, after the flags; an OP_QUERY, which a driver may send for the
// first hello of a connection, after the flags, the collection name and two
// counts.
func commandName(message []byte) string {
	body := message[16:]
	switch binary.LittleEndian.Uint32(message[12:16]) {
	case opMsg:
		if len(body) < 5 || body[4] != 0 {
			return "unreadable"
		}
		return firstKey(body[5:])
	case opQuery:
		if len(body) < 4 {
			return "unreadable"
		}
		end := slices.Index(body[4:], 0)
		if end < 0 || len(body) < 4+end+1+8 {
			return "unreadable"
		}
		return firstKey(body[4+end+1+8:])
	default:
		return fmt.Sprintf("opcode %d", binary.LittleEndian.Uint32(message[12:16]))
	}
}

// firstKey returns the name of the first element of a BSON document: the
// byte after the document's length is the element's type, and its name
// follows, ended by a NUL byte. When the element is a string, such as the
// collection a find names, its value follows the name.
func firstKey(document []byte) string {
	if len(document) < 6 {
		return "unreadable"
	}
	name := document[5:]
	end := slices.Index(name, 0)
	if end < 0 {
		return "unreadable"
	}
	key := string(name[:end])
	const bsonString = 0x02
	value := name[end+1:]
	if document[4] != bsonString || len(value) < 5 {
		return key
	}
	size := int(binary.LittleEndian.Uint32(value))
	if size < 1 || len(value) < 4+size {
		return key
	}
	return key + " " + string(value[4:4+size-1])
}

// formatCounts writes counts as name=n, sorted by name.
func formatCounts(counts map[string]int) string {
	names := slices.Sorted(maps.Keys(counts))
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", name, counts[name]))
	}
	return strings.Join(parts, " ")
}
