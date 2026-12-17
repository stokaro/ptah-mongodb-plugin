//go:build integration

package integration_test

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	qt "github.com/frankban/quicktest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	protocol "ptah.run/provider-sdk/protocol/experimental"
	"ptah.run/provider-sdk/provider"
	providerruntime "ptah.run/provider-sdk/runtime"

	"github.com/stokaro/ptah-mongodb-plugin/internal/backend"
	"github.com/stokaro/ptah-mongodb-plugin/internal/codec"
	"github.com/stokaro/ptah-mongodb-plugin/internal/model"
)

// The variables that name the server the live tests run against. A live test
// without them fails; none skips.
const (
	// uriVariable is a MongoDB URI of the server, such as
	// mongodb://127.0.0.1:27017/ or mongodb://127.0.0.1:27017/?replicaSet=rs0.
	// Its path is replaced: each test takes a database of its own and drops
	// it when it ends.
	uriVariable = "PTAH_MONGODB_TEST_URI"
	// lineVariable is the release line of the server, 8.0 or 9.0. A test
	// checks the server's version against it and expects what that line
	// does.
	lineVariable = "PTAH_MONGODB_TEST_LINE"
	// topologyVariable is standalone or replicaset. A test checks the
	// server's topology against it.
	topologyVariable = "PTAH_MONGODB_TEST_TOPOLOGY"
	// authVariable is enforced when the server checks privileges, so the
	// URI carries a root login with authSource=admin, or none when it does
	// not. A test checks the server against it and expects what the mode
	// does.
	authVariable = "PTAH_MONGODB_TEST_AUTH"
	// shardVariable is a MongoDB URI of a member of a shard's replica set, a
	// mongod started with --shardsvr --replSet, of the release line
	// lineVariable names. Its path is replaced as the path of uriVariable is.
	shardVariable = "PTAH_MONGODB_TEST_SHARD_URI"
)

// server is the live server of the test environment.
type server struct {
	uri, line, topology, auth string
	client                    *mongo.Client
}

func liveServer(c *qt.C) server {
	c.Helper()
	s := server{uri: os.Getenv(uriVariable), line: os.Getenv(lineVariable), topology: os.Getenv(topologyVariable), auth: os.Getenv(authVariable)}
	c.Assert(s.uri, qt.Not(qt.Equals), "", qt.Commentf("%s names the MongoDB server the live tests run against", uriVariable))
	c.Assert([]string{"8.0", "9.0"}, qt.Contains, s.line, qt.Commentf("%s is the server's release line", lineVariable))
	c.Assert([]string{"standalone", "replicaset"}, qt.Contains, s.topology, qt.Commentf("%s is the server's topology", topologyVariable))
	c.Assert([]string{"enforced", "none"}, qt.Contains, s.auth, qt.Commentf("%s says whether the server checks privileges", authVariable))
	client, err := mongo.Connect(options.Client().ApplyURI(s.uri).SetTimeout(time.Minute))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	s.client = client
	return s
}

// shardMember is the member of a shard's replica set of the test
// environment, of the live server's release line.
func shardMember(c *qt.C) server {
	c.Helper()
	live := liveServer(c)
	s := server{uri: os.Getenv(shardVariable), line: live.line, topology: "replicaset", auth: "none"}
	c.Assert(s.uri, qt.Not(qt.Equals), "", qt.Commentf("%s names a member of a shard's replica set", shardVariable))
	client, err := mongo.Connect(options.Client().ApplyURI(s.uri).SetTimeout(time.Minute))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	s.client = client
	build, err := s.run(c, "admin", bson.D{{Key: "buildInfo", Value: 1}})
	c.Assert(err, qt.IsNil)
	c.Assert(build.Lookup("version").StringValue(), qt.Matches, regexp.QuoteMeta(s.line)+`\..*`, qt.Commentf("%s names a server of line %s", shardVariable, s.line))
	return s
}

// freshDatabase returns the name of a database no other test uses and its
// address, and drops the database when the test ends.
func (s server) freshDatabase(c *qt.C) (name, address string) {
	c.Helper()
	name = "ptah_t_" + strings.ToLower(rand.Text()[:12])
	c.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c.Check(s.client.Database(name).Drop(ctx), qt.IsNil)
	})
	return name, s.address(c, name)
}

// address returns the server's URI with database as its path.
func (s server) address(c *qt.C, database string) string {
	c.Helper()
	parsed, err := url.Parse(s.uri)
	c.Assert(err, qt.IsNil)
	parsed.Path = "/" + database
	return parsed.String()
}

// addressWithLogin returns the server's URI with database as its path and
// a login of a user defined in database, which is where the server then
// authenticates it.
func (s server) addressWithLogin(c *qt.C, database, user, password string) string {
	c.Helper()
	parsed, err := url.Parse(s.address(c, database))
	c.Assert(err, qt.IsNil)
	parsed.User = url.UserPassword(user, password)
	query := parsed.Query()
	query.Del("authSource")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// run runs a command in database and returns its reply.
func (s server) run(c *qt.C, database string, command bson.D) (bson.Raw, error) {
	c.Helper()
	return s.client.Database(database).RunCommand(c.Context(), command).Raw()
}

// must runs a command in database that has to succeed.
func (s server) must(c *qt.C, database string, command bson.D) {
	c.Helper()
	_, err := s.run(c, database, command)
	c.Assert(err, qt.IsNil, qt.Commentf("%v", command))
}

// insert inserts documents, a canonical Extended JSON array, into
// collection.
func (s server) insert(c *qt.C, database, collection, documents string) {
	c.Helper()
	wrapped := ejson(c, `{"documents":`+documents+`}`)
	s.must(c, database, bson.D{{Key: "insert", Value: collection}, {Key: "documents", Value: wrapped.Lookup("documents")}})
}

// settledIndexes returns the names of collection's indexes once no
// createIndexes on it is in progress, reading $currentOp every 200 ms for at
// most limit. listIndexes lists an index from the start of its build, and
// on a standalone server its build information does not tell a finished
// build apart (8.0.40, 9.0.9); $currentOp lists the build until it ends.
func (s server) settledIndexes(c *qt.C, database, collection string, limit time.Duration) []string {
	c.Helper()
	builds := bson.D{
		{Key: "aggregate", Value: 1},
		{Key: "pipeline", Value: bson.A{
			bson.D{{Key: "$currentOp", Value: bson.D{{Key: "allUsers", Value: true}, {Key: "idleConnections", Value: false}}}},
			bson.D{{Key: "$match", Value: bson.D{{Key: "ns", Value: database + "." + collection}, {Key: "command.createIndexes", Value: bson.D{{Key: "$exists", Value: true}}}}}},
		}},
		{Key: "cursor", Value: bson.D{}},
	}
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		reply, err := s.run(c, "admin", builds)
		c.Assert(err, qt.IsNil)
		running, err := reply.Lookup("cursor", "firstBatch").Array().Values()
		c.Assert(err, qt.IsNil)
		if len(running) == 0 {
			return s.indexNames(c, database, collection)
		}
	}
	c.Fatalf("an index build on %s is still in progress after %s", collection, limit)
	return nil
}

// indexNames returns the names listIndexes reports for collection.
func (s server) indexNames(c *qt.C, database, collection string) []string {
	c.Helper()
	reply, err := s.run(c, database, bson.D{{Key: "listIndexes", Value: collection}})
	c.Assert(err, qt.IsNil)
	batch, err := reply.Lookup("cursor", "firstBatch").Array().Values()
	c.Assert(err, qt.IsNil)
	var names []string
	for _, index := range batch {
		names = append(names, index.Document().Lookup("name").StringValue())
	}
	return names
}

// featureCompatibility reads the server's featureCompatibilityVersion.
func (s server) featureCompatibility(c *qt.C) string {
	c.Helper()
	reply, err := s.run(c, "admin", bson.D{{Key: "getParameter", Value: 1}, {Key: "featureCompatibilityVersion", Value: 1}})
	c.Assert(err, qt.IsNil)
	return reply.Lookup("featureCompatibilityVersion", "version").StringValue()
}

// replicaSet reports whether the server is a replica set member.
func (s server) replicaSet(c *qt.C) bool {
	c.Helper()
	reply, err := s.run(c, "admin", bson.D{{Key: "hello", Value: 1}})
	c.Assert(err, qt.IsNil)
	_, err = reply.LookupErr("setName")
	return err == nil
}

func startProvider(c *qt.C) *providerruntime.Client {
	c.Helper()
	return startProviderListing(c, []string{provider.ErrorReasonsFeature})
}

// startProviderListing starts the provider for a host that lists
// hostFeatures.
func startProviderListing(c *qt.C, hostFeatures []string) *providerruntime.Client {
	c.Helper()
	binary, digest := providerBinary(c)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := providerruntime.Start(ctx, providerruntime.Options{
		Executable: binary, SHA256: digest, ProviderID: backend.ProviderID, HostFeatures: hostFeatures,
		RequiredFeatures: []string{provider.InspectFeature},
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(client.Close)
	return client
}

func openSession(c *qt.C, client *providerruntime.Client, address string) *protocol.Session {
	c.Helper()
	session, err := client.Open(c.Context(), &protocol.OpenRequest{Engine: model.Engine, Address: address})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { _ = client.CloseSession(context.Background(), session.GetId()) })
	return session
}

// declaration is one object a test creates on the server and declares: its
// kind, collection (for an index), name, and options or specification as
// canonical Extended JSON, exactly as the server receives it.
type declaration struct {
	kind, collection, name, doc string
	// absent declares that the object must not exist, as absent = true
	// does: its value is the absent value, {absent: true}.
	absent bool
	// allIndexes declares that a collection owns every index it has, as
	// indexes = "all" does.
	allIndexes bool
	// renamedFrom names the collection a declared collection is renamed
	// from, as renamed_from does.
	renamedFrom string
}

// gone declares d absent.
func gone(d declaration) declaration {
	d.absent, d.doc = true, ""
	return d
}

func ejson(c *qt.C, text string) bson.Raw {
	c.Helper()
	doc, err := codec.ParseCanonical([]byte(text), codec.Authored)
	c.Assert(err, qt.IsNil, qt.Commentf("%s", text))
	return doc
}

// command is the command that creates d.
func (d declaration) command(c *qt.C) bson.D {
	c.Helper()
	doc := ejson(c, d.doc)
	elements, err := doc.Elements()
	c.Assert(err, qt.IsNil)
	switch d.kind {
	case model.KindIndex:
		spec := bson.D{{Key: "name", Value: d.name}}
		for _, element := range elements {
			if element.Key() != "name" {
				spec = append(spec, bson.E{Key: element.Key(), Value: element.Value()})
			}
		}
		return bson.D{{Key: "createIndexes", Value: d.collection}, {Key: "indexes", Value: bson.A{spec}}}
	default:
		command := bson.D{{Key: "create", Value: d.name}}
		for _, element := range elements {
			command = append(command, bson.E{Key: element.Key(), Value: element.Value()})
		}
		return command
	}
}

func (d declaration) subject(database string) model.Subject {
	return model.Subject{Kind: d.kind, Database: database, Collection: d.collection, Name: d.name}
}

// payload is d's desired payload.
func (d declaration) payload(c *qt.C) []byte {
	c.Helper()
	if d.absent {
		absent, err := model.AbsentPayload()
		c.Assert(err, qt.IsNil)
		return absent
	}
	doc := ejson(c, d.doc)
	var out []byte
	var err error
	switch d.kind {
	case model.KindCollection:
		out, err = model.Collection{Options: doc, AllIndexes: d.allIndexes, RenamedFrom: d.renamedFrom}.Payload()
	case model.KindView:
		out, err = model.View{Options: doc}.Payload()
	default:
		out, err = model.Index{Spec: doc}.Payload()
	}
	c.Assert(err, qt.IsNil)
	return out
}

func envelope(kind string, representation protocol.ValueInput_Representation, owner *protocol.Reference, body []byte) *protocol.Envelope {
	m := model.Model(kind, representation)
	return &protocol.Envelope{
		ProviderId: backend.ProviderID, Kind: kind, SchemaVersion: m.GetSchemaVersion(), Encoding: m.GetEncoding(),
		Owner: owner, Payload: body, DefinitionSha256: m.GetDefinitionSha256(),
	}
}

// normalize sends envelopes through the provider's NormalizeValues as one
// batch of representation and returns them as comparison records, the way
// a host builds them: subjects are local, since a declared object names no
// database and the comparison binds an observed one to the database it was
// read in through its owner.
func normalize(c *qt.C, client *providerruntime.Client, representation protocol.ValueInput_Representation, envelopes []*protocol.Envelope) []*protocol.ComparisonRecord {
	c.Helper()
	request := &protocol.NormalizeValuesRequest{Engine: model.Engine}
	for i, value := range envelopes {
		request.Values = append(request.Values, &protocol.ValueInput{Id: strconv.Itoa(i), Representation: representation, Value: value})
	}
	result, err := client.NormalizeValues(c.Context(), request)
	c.Assert(err, qt.IsNil)
	records := make([]*protocol.ComparisonRecord, 0, len(result.GetValues()))
	for _, value := range result.GetValues() {
		subject, err := model.ParseReference(value.GetNormalizedOwner())
		c.Assert(err, qt.IsNil)
		records = append(records, &protocol.ComparisonRecord{Subject: subject.Local().Identity(), Kind: subject.Kind, Value: value})
	}
	slices.SortFunc(records, func(a, b *protocol.ComparisonRecord) int {
		return provider.CompareIdentities(a.GetSubject(), b.GetSubject())
	})
	return records
}

// desiredState is the declarations as the desired side of a comparison, with
// knowledge of the whole database. A declaration names no database. An
// absent declaration is the absent value, as a decoded absent = true is; an
// object no declaration names is left alone.
func desiredState(c *qt.C, client *providerruntime.Client, database string, declarations []declaration) *protocol.ComparisonState {
	c.Helper()
	var envelopes []*protocol.Envelope
	coverage := &protocol.ComparisonCoverage{}
	for _, d := range declarations {
		envelopes = append(envelopes, envelope(d.kind, protocol.ValueInput_DESIRED, d.subject("").Reference(), d.payload(c)))
	}
	for _, kind := range model.ObjectKinds {
		coverage.Kinds = append(coverage.Kinds, &protocol.ComparisonKindCoverage{
			Model: model.Model(kind, protocol.ValueInput_DESIRED),
			Sources: []*protocol.ComparisonKnowledgeSource{{
				Outside: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_UNINSPECTED, Reason: "the declaration speaks for its database alone"},
				Regions: []*protocol.ComparisonRegion{{
					Scope:     &protocol.ComparisonNamespace{Database: &protocol.ComparisonPart{Source: database, Normalized: database}},
					Knowledge: &protocol.ModelKnowledge{State: protocol.ModelKnowledge_COMPLETE},
				}},
			}},
		})
	}
	return &protocol.ComparisonState{Representation: protocol.ValueInput_DESIRED, Records: normalize(c, client, protocol.ValueInput_DESIRED, envelopes), Coverage: coverage}
}

// currentState inspects the session's database and returns it as the
// current side of a comparison, with the coverage the inspection reported.
func currentState(c *qt.C, client *providerruntime.Client, session *protocol.Session) (*protocol.ComparisonState, *protocol.Schema) {
	c.Helper()
	schema, err := client.Inspect(c.Context(), &protocol.InspectRequest{SessionId: session.GetId()})
	c.Assert(err, qt.IsNil)
	coverage := &protocol.ComparisonCoverage{}
	for _, kind := range schema.GetCoverage().GetKinds() {
		source := &protocol.ComparisonKnowledgeSource{Outside: kind.GetKnowledge()}
		for _, region := range kind.GetRegions() {
			scope := &protocol.ComparisonNamespace{Database: part(region.GetScope().GetDatabase())}
			for _, prefix := range region.GetScope().GetPathPrefix() {
				scope.PathPrefix = append(scope.PathPrefix, part(prefix))
			}
			source.Regions = append(source.Regions, &protocol.ComparisonRegion{Scope: scope, Knowledge: region.GetKnowledge()})
		}
		coverage.Kinds = append(coverage.Kinds, &protocol.ComparisonKindCoverage{Model: kind.GetModel(), Sources: []*protocol.ComparisonKnowledgeSource{source}})
	}
	for _, subject := range schema.GetCoverage().GetSubjects() {
		parsed, err := model.ParseReference(subject.GetNormalizedSubject())
		c.Assert(err, qt.IsNil)
		coverage.Subjects = append(coverage.Subjects, &protocol.ComparisonSubjectCoverage{Kind: subject.GetKind(), Subject: parsed.Identity(), Knowledge: subject.GetKnowledge()})
	}
	records := normalize(c, client, protocol.ValueInput_OBSERVED, schema.GetNativeObjects())
	return &protocol.ComparisonState{Representation: protocol.ValueInput_OBSERVED, Records: records, Coverage: coverage}, schema
}

func part(component *protocol.NamespaceComponent) *protocol.ComparisonPart {
	if component == nil {
		return nil
	}
	return &protocol.ComparisonPart{Source: component.GetSource(), Normalized: component.GetNormalized()}
}

// compareModels compares desired with current in database through the
// provider and renders each change as "action kind collection/name
// [fields]" and each undecided entry as "undecided kind collection/name:
// reason".
func compareModels(c *qt.C, client *providerruntime.Client, database string, desired, current *protocol.ComparisonState) []string {
	c.Helper()
	result, err := client.CompareModels(c.Context(), &protocol.CompareModelsRequest{
		Engine: model.Engine, ComparisonId: backend.ComparisonID, Kinds: model.ObjectKinds, Identifiers: identifiers(),
		DatabasePath: database, Desired: desired, Current: current,
	})
	c.Assert(err, qt.IsNil)
	var out []string
	for _, change := range result.GetChanges() {
		subject, err := model.ParseReference(change.GetValue().GetValue().GetOwner())
		c.Assert(err, qt.IsNil)
		decoded, err := model.DecodeChange(subject.Kind, change.GetValue().GetValue().GetPayload())
		c.Assert(err, qt.IsNil)
		line := decoded.Action + " " + label(subject)
		if len(decoded.Fields) != 0 {
			line += " [" + strings.Join(decoded.Fields, " ") + "]"
		}
		out = append(out, line)
	}
	for _, undecided := range result.GetUndecided() {
		name := undecided.GetSubject().GetName().GetNormalized()
		for _, p := range undecided.GetSubject().GetPath() {
			name = p.GetNormalized() + "/" + name
		}
		out = append(out, "undecided "+strings.TrimPrefix(undecided.GetKind(), "ptah.run/mongodb/")+" "+name+": "+undecided.GetReason())
	}
	return out
}

func label(s model.Subject) string {
	name := s.Name
	if s.Collection != "" {
		name = s.Collection + "/" + name
	}
	return strings.TrimPrefix(s.Kind, "ptah.run/mongodb/") + " " + name
}

// merged returns the lines of both lists, sorted.
func merged(a, b []string) []string {
	out := append(append([]string(nil), a...), b...)
	slices.Sort(out)
	return out
}
