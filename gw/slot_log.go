package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/iodesystems/gwag/v2/gw/ir"
)

// The slot log (feature level levelSlotLog). Which schema each slot
// has is decided by a replicated state machine, not by the registry:
//
//   - The GWAG_SLOTLOG stream holds one entry per Register on
//     gwag.slotlog.e (the bindings' kind, schema hash and schema
//     object) and remove entries. A Register appends with a plain
//     publish.
//   - Every node applies the entries in stream sequence order and
//     decides accept or reject for each one against the state the
//     accepted entries before it built, with the registration check
//     (schema_check.go). The verdict is a function of the log alone,
//     so every node, a late joiner included, reaches the same one.
//   - The receiving node waits until its entry is applied here and
//     answers with its verdict.
//   - The schema bytes live in the gwag-slot-schemas object store,
//     named by the SHA-256 of the blob (schemaBlob); entries and
//     registry values carry the name only. Objects are chunked, so a
//     schema is not bound by the NATS max_payload.
//   - The registry KV says which replicas are alive. A slot is served
//     when the log accepted it and a live replica with the accepted
//     hash is in the registry (reconciler.go). A replica of another
//     hash is kept as an unaccepted instance and not joined.
//   - When no live replica of an accepted slot is left, any node
//     appends remove{slot, hash, after}. It is accepted when the slot
//     still has that hash and no set entry for it came after after
//     (the log position the node had applied when it looked), so
//     duplicates from several nodes do nothing.
//   - Compaction: a snapshot of the state at S (an object; a small
//     message on gwag.slotlog.snap names it) lets a node start at S.
//     After a snapshot is published, entries up to the previous
//     snapshot are purged, and objects no longer referenced are
//     deleted (snapshotLog).
//
// The verdict depends on the log and on this node's config
// (transforms, allowed tiers), which must be the same on every node.
// It does not depend on library Add* slots (local to a node), on
// deprecations, or on the stable KV: the stable vN of a namespace is
// its highest accepted vN.

const (
	slotLogStream       = "GWAG_SLOTLOG"
	slotLogEntrySubject = "gwag.slotlog.e"
	slotLogSnapSubject  = "gwag.slotlog.snap"
	slotSchemasBucket   = "gwag-slot-schemas"
)

var (
	// slotLogSnapEvery is how many entries the leader applies between
	// snapshots. A variable for tests.
	slotLogSnapEvery uint64 = 512
	// blobGCGrace: an unreferenced schema object younger than this is
	// kept: a Register puts the object before it appends the entry
	// that names it, within its request deadline. A variable for
	// tests.
	blobGCGrace = 10 * time.Minute
	// removeGrace: an accepted slot with no live replica on this node
	// for this long gets a remove entry (a Register whose registry
	// put failed, a replica gone while no node was watching).
	removeGrace = registryTTL
)

// schemaBlob is the content of a schema object: what a registry value
// carries for the slot's schema.
type schemaBlob struct {
	Kind                 string            `json:"kind"`
	ProtoSource          []byte            `json:"proto_source,omitempty"`
	ProtoImports         map[string][]byte `json:"proto_imports,omitempty"`
	OpenAPISpec          []byte            `json:"openapi_spec,omitempty"`
	GraphQLIntrospection []byte            `json:"graphql_introspection,omitempty"`
}

// encode returns the blob bytes and their name (hex SHA-256).
// encoding/json sorts map keys, so equal blobs encode equal.
func (b schemaBlob) encode() ([]byte, string) {
	raw, _ := json.Marshal(b)
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func blobOfPrepared(p *preparedBinding) schemaBlob {
	b := schemaBlob{Kind: p.kind().String()}
	switch {
	case p.isGraphQL:
		b.GraphQLIntrospection = p.graphqlIntrospection
	case p.isOpenAPI:
		b.OpenAPISpec = p.openAPISpec
	default:
		b.ProtoSource, b.ProtoImports = p.protoSource, p.protoImports
	}
	return b
}

func blobOfValue(v *registryValue) schemaBlob {
	switch {
	case v.IsGraphQL():
		return schemaBlob{Kind: slotKindGraphQL.String(), GraphQLIntrospection: v.GraphQLIntrospection}
	case v.IsOpenAPI():
		return schemaBlob{Kind: slotKindOpenAPI.String(), OpenAPISpec: v.OpenAPISpec}
	default:
		return schemaBlob{Kind: slotKindProto.String(), ProtoSource: v.ProtoSource, ProtoImports: v.ProtoImports}
	}
}

// fill copies the blob's schema into a registry value that carries
// only its name.
func (b schemaBlob) fill(v *registryValue) {
	v.ProtoSource, v.ProtoImports = b.ProtoSource, b.ProtoImports
	v.OpenAPISpec = b.OpenAPISpec
	v.GraphQLIntrospection = b.GraphQLIntrospection
}

func parseSlotKind(s string) slotKind {
	for _, k := range []slotKind{slotKindProto, slotKindOpenAPI, slotKindGraphQL} {
		if k.String() == s {
			return k
		}
	}
	return 0
}

// slotLogEntry is one message on gwag.slotlog.e.
type slotLogEntry struct {
	Op       string           `json:"op"` // "set" or "remove"
	Bindings []slotLogBinding `json:"bindings,omitempty"`
	// remove
	NS    string `json:"ns,omitempty"`
	Ver   string `json:"ver,omitempty"`
	Hash  string `json:"hash,omitempty"`
	After uint64 `json:"after,omitempty"`
	// who wrote it, for logs
	RegID string `json:"reg_id,omitempty"`
	Node  string `json:"node,omitempty"`
}

type slotLogBinding struct {
	NS   string `json:"ns"`
	Ver  string `json:"ver"`
	Kind string `json:"kind"`
	Hash string `json:"hash"`
	Blob string `json:"blob"`
}

// logSlot is a slot in the accepted state.
type logSlot struct {
	kind    slotKind
	hash    [32]byte
	blob    string
	since   uint64 // entry that set this hash
	lastSet uint64 // last accepted set entry naming the slot
	cand    *slot  // baked, for the check
}

// slotLog is a node's copy of the state machine. State fields are
// guarded by g.mu; the applier goroutine is the only writer.
type slotLog struct {
	g      *Gateway
	js     jetstream.JetStream
	stream jetstream.Stream
	obj    jetstream.ObjectStore

	applied uint64
	slots   map[poolKey]*logSlot
	names   schemaNameIndex
	// refs is the last entry that named each blob.
	refs map[string]uint64
	// snapSeq is the S of the snapshot this node loaded or wrote.
	snapSeq uint64
	// snapping is set while a snapshot is written.
	snapping bool

	bmu   sync.Mutex
	blobs map[string]*schemaBlob

	vmu      sync.Mutex
	verdicts map[uint64]error
	vorder   []uint64
	vch      chan struct{} // closed on every apply

	// onChange is called (outside g.mu, in apply order) with the
	// slots an applied entry changed.
	onChange func([]poolKey)

	// removal bookkeeping (removeLoop): absent is when an accepted
	// slot was first seen without a live replica here; drops are
	// slots whose last replica left here; adopted are registry keys
	// of values written before the level that this node appended.
	rmu     sync.Mutex
	absent  map[poolKey]time.Time
	drops   map[poolKey]bool
	adopted map[string]bool
	changed map[poolKey]bool
	kick    chan struct{}
}

var errSlotLogVerdictGone = errors.New("slot log: verdict no longer held")

func openSlotLog(ctx context.Context, g *Gateway, js jetstream.JetStream, r int) (*slotLog, error) {
	cfg := jetstream.StreamConfig{
		Name:      slotLogStream,
		Subjects:  []string{slotLogEntrySubject, slotLogSnapSubject},
		Storage:   jetstream.FileStorage,
		Replicas:  max(r, 1),
		Retention: jetstream.LimitsPolicy,
	}
	st, err := js.CreateStream(ctx, cfg)
	if err != nil && cfg.Replicas > 1 && noPlacementErr(err) {
		cfg.Replicas = 1
		st, err = js.CreateStream(ctx, cfg)
	}
	if err != nil && !errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
		return nil, fmt.Errorf("%s stream: %w", slotLogStream, err)
	}
	if st == nil {
		if st, err = js.Stream(ctx, slotLogStream); err != nil {
			return nil, fmt.Errorf("%s stream: %w", slotLogStream, err)
		}
	}
	ocfg := jetstream.ObjectStoreConfig{Bucket: slotSchemasBucket, Storage: jetstream.FileStorage, Replicas: max(r, 1)}
	obj, err := js.CreateObjectStore(ctx, ocfg)
	if err != nil && ocfg.Replicas > 1 && noPlacementErr(err) {
		ocfg.Replicas = 1
		obj, err = js.CreateObjectStore(ctx, ocfg)
	}
	if err != nil && !errors.Is(err, jetstream.ErrBucketExists) {
		return nil, fmt.Errorf("%s object store: %w", slotSchemasBucket, err)
	}
	if obj == nil {
		if obj, err = js.ObjectStore(ctx, slotSchemasBucket); err != nil {
			return nil, fmt.Errorf("%s object store: %w", slotSchemasBucket, err)
		}
	}
	return &slotLog{
		g: g, js: js, stream: st, obj: obj,
		slots:    map[poolKey]*logSlot{},
		refs:     map[string]uint64{},
		blobs:    map[string]*schemaBlob{},
		verdicts: map[uint64]error{},
		vch:      make(chan struct{}),
		absent:   map[poolKey]time.Time{},
		drops:    map[poolKey]bool{},
		adopted:  map[string]bool{},
		kick:     make(chan struct{}, 1),
	}, nil
}

// slotLogActive returns the slot log when the cluster runs at
// levelSlotLog, else nil.
func (g *Gateway) slotLogActive() *slotLog {
	if g.cfg.cluster == nil || !g.clusterFeatureOn(levelSlotLog) {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.peers == nil {
		return nil
	}
	return g.peers.slog
}

// putBlob stores a schema object. Put again when it exists: that
// refreshes its time for the GC grace.
func (l *slotLog) putBlob(ctx context.Context, raw []byte, name string) error {
	if _, err := l.obj.PutBytes(ctx, name, raw); err != nil {
		return err
	}
	var b schemaBlob
	if json.Unmarshal(raw, &b) == nil {
		l.bmu.Lock()
		l.blobs[name] = &b
		l.bmu.Unlock()
	}
	return nil
}

// blob returns a schema object, from the cache or the store.
func (l *slotLog) blob(ctx context.Context, name string) (*schemaBlob, error) {
	l.bmu.Lock()
	b := l.blobs[name]
	l.bmu.Unlock()
	if b != nil {
		return b, nil
	}
	raw, err := l.obj.GetBytes(ctx, name)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != name {
		return nil, fmt.Errorf("schema object %s: content does not match its name", name)
	}
	b = &schemaBlob{}
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, fmt.Errorf("schema object %s: %w", name, err)
	}
	l.bmu.Lock()
	l.blobs[name] = b
	l.bmu.Unlock()
	return b, nil
}

// blobWait is blob that retries until the object is there or ctx
// ends. The applier cannot decide an entry without its schema; the
// object is put before the entry is appended, so a missing one is a
// replica that is behind, or a Register that is putting it again.
func (l *slotLog) blobWait(ctx context.Context, name string) (*schemaBlob, error) {
	backoff := 50 * time.Millisecond
	for n := 0; ; n++ {
		b, err := l.blob(ctx, name)
		if err == nil || ctx.Err() != nil {
			return b, err
		}
		if n == 20 {
			l.g.cfg.cluster.Server.Warnf("gateway: slot log: schema object %s: %v; waiting for it", name, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 2*time.Second {
			backoff *= 2
		}
	}
}

// candidateFromBlob builds the slot a set binding would put at key,
// as checkPreparedLocked builds a Register's candidates.
func candidateFromBlob(key poolKey, b *schemaBlob) (*slot, error) {
	c := &slot{key: key, kind: parseSlotKind(b.Kind)}
	switch c.kind {
	case slotKindGraphQL:
		c.graphql = &graphQLSource{rawIntrospection: b.GraphQLIntrospection}
	case slotKindOpenAPI:
		loader := openapi3.NewLoader()
		loader.IsExternalRefsAllowed = false
		doc, err := loader.LoadFromData(b.OpenAPISpec)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: parse openapi spec: %w", key.namespace, key.version, err)
		}
		c.openapi = &openAPISource{doc: doc}
	case slotKindProto:
		fd, err := compileProtoBytes(key.namespace+".proto", b.ProtoSource, b.ProtoImports)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: compile proto: %w", key.namespace, key.version, err)
		}
		bindings, err := extractChannelBindings(fd)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", key.namespace, key.version, err)
		}
		c.channelBindings = bindings
		c.proto = &pool{file: fd}
	default:
		return nil, fmt.Errorf("%s/%s: unknown schema kind %q", key.namespace, key.version, b.Kind)
	}
	return c, nil
}

// viewLocked is the accepted state as a check view. Caller holds g.mu.
func (l *slotLog) viewLocked() checkView {
	slots := make(map[poolKey]*slot, len(l.slots))
	stable := map[string]int{}
	for k, s := range l.slots {
		if s.cand != nil {
			slots[k] = s.cand
		}
		if n := ir.ParseRuntimeVersionN(k.version); n > stable[k.namespace] {
			stable[k.namespace] = n
		}
	}
	return checkView{slots: slots, names: &l.names, stableVN: stable}
}

// identicalLocked reports whether every binding of a set entry names
// the kind and hash its slot already has. Caller holds g.mu.
func (l *slotLog) identicalLocked(b slotLogBinding) bool {
	cur := l.slots[poolKey{namespace: b.NS, version: b.Ver}]
	return cur != nil && cur.kind.String() == b.Kind && hex.EncodeToString(cur.hash[:]) == b.Hash
}

// applyLocked decides entry seq against the state and applies it.
// blobs holds the schema of each binding that is not identical.
// Returns the verdict (nil = accepted) and the slots it changed.
// Caller holds g.mu.
func (l *slotLog) applyLocked(seq uint64, e *slotLogEntry, blobs map[string]*schemaBlob) (error, []poolKey) {
	g := l.g
	var changed []poolKey
	switch e.Op {
	case "set":
		var cands []*slot
		view := l.viewLocked()
		for _, b := range e.Bindings {
			key := poolKey{namespace: b.NS, version: b.Ver}
			if l.identicalLocked(b) {
				continue
			}
			if err := validateNS(b.NS); err != nil {
				return err, nil
			}
			if err := g.checkVersionTierAllowed(b.Ver); err != nil {
				return err, nil
			}
			if cur := l.slots[key]; cur != nil && b.Ver != "unstable" {
				return fmt.Errorf("%s/%s already registered with a different schema; vN is locked once registered (cut v(N+1) for a new schema, or use unstable for the mutable slot)", b.NS, b.Ver), nil
			}
			blob := blobs[b.Blob]
			if blob == nil || blob.Kind != b.Kind {
				return fmt.Errorf("%s/%s: schema object %s missing or of another kind", b.NS, b.Ver, b.Blob), nil
			}
			c, err := candidateFromBlob(key, blob)
			if err != nil {
				return err, nil
			}
			if err := checkCrossSlotBindings(view.slots, key, c.channelBindings); err != nil {
				return err, nil
			}
			cands = append(cands, c)
		}
		if len(cands) > 0 {
			if err := g.checkViewLocked(view, cands...); err != nil {
				return err, nil
			}
		}
		byKey := map[poolKey]*slot{}
		for _, c := range cands {
			byKey[c.key] = c
		}
		for _, b := range e.Bindings {
			key := poolKey{namespace: b.NS, version: b.Ver}
			l.refs[b.Blob] = seq
			if cur := l.slots[key]; cur != nil && byKey[key] == nil {
				cur.lastSet = seq
				continue
			}
			var hash [32]byte
			hb, _ := hex.DecodeString(b.Hash)
			copy(hash[:], hb)
			l.slots[key] = &logSlot{kind: parseSlotKind(b.Kind), hash: hash, blob: b.Blob, since: seq, lastSet: seq, cand: byKey[key]}
			l.names.markDirty(key.namespace)
			changed = append(changed, key)
		}
		return nil, changed
	case "remove":
		key := poolKey{namespace: e.NS, version: e.Ver}
		cur := l.slots[key]
		switch {
		case cur == nil:
			return fmt.Errorf("%s/%s: not registered", e.NS, e.Ver), nil
		case hex.EncodeToString(cur.hash[:]) != e.Hash:
			return fmt.Errorf("%s/%s: registered with another schema since", e.NS, e.Ver), nil
		case cur.lastSet > e.After:
			return fmt.Errorf("%s/%s: registered again at %d, after %d", e.NS, e.Ver, cur.lastSet, e.After), nil
		}
		delete(l.slots, key)
		l.names.markDirty(key.namespace)
		return nil, []poolKey{key}
	}
	return fmt.Errorf("unknown slot log op %q", e.Op), nil
}

// recordVerdict keeps seq's verdict for a waiting Register and wakes
// the waiters.
func (l *slotLog) recordVerdict(seq uint64, verdict error) {
	l.vmu.Lock()
	l.verdicts[seq] = verdict
	l.vorder = append(l.vorder, seq)
	for len(l.vorder) > 4096 {
		delete(l.verdicts, l.vorder[0])
		l.vorder = l.vorder[1:]
	}
	close(l.vch)
	l.vch = make(chan struct{})
	l.vmu.Unlock()
}

// waitVerdict waits until entry seq is applied here and returns its
// verdict (nil = accepted).
func (l *slotLog) waitVerdict(ctx context.Context, seq uint64) (error, error) {
	for {
		l.vmu.Lock()
		v, ok := l.verdicts[seq]
		ch := l.vch
		l.vmu.Unlock()
		if ok {
			return v, nil
		}
		l.g.mu.Lock()
		applied := l.applied
		l.g.mu.Unlock()
		if applied >= seq {
			l.vmu.Lock()
			v, ok := l.verdicts[seq]
			l.vmu.Unlock()
			if ok {
				return v, nil
			}
			return nil, errSlotLogVerdictGone
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch:
		}
	}
}

// lastEntrySeq is the sequence of the last entry in the stream, 0
// when there is none.
func (l *slotLog) lastSeq(ctx context.Context, subject string) (uint64, []byte, error) {
	m, err := l.stream.GetLastMsgForSubject(ctx, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	return m.Sequence, m.Data, nil
}

// slotLogSnapshot is the content of a snapshot object.
type slotLogSnapshot struct {
	Seq   uint64            `json:"seq"`
	Slots []slotLogSnapSlot `json:"slots"`
}

type slotLogSnapSlot struct {
	NS      string `json:"ns"`
	Ver     string `json:"ver"`
	Kind    string `json:"kind"`
	Hash    string `json:"hash"`
	Blob    string `json:"blob"`
	Since   uint64 `json:"since"`
	LastSet uint64 `json:"last_set"`
}

// slotLogSnapMsg is a message on gwag.slotlog.snap.
type slotLogSnapMsg struct {
	Seq    uint64 `json:"seq"`
	Object string `json:"object"`
	Prev   uint64 `json:"prev,omitempty"`
}

func snapObjectName(seq uint64) string { return fmt.Sprintf("snap-%020d", seq) }

// snapshotLocked returns the state as a snapshot. Caller holds g.mu.
func (l *slotLog) snapshotLocked() slotLogSnapshot {
	snap := slotLogSnapshot{Seq: l.applied}
	for k, s := range l.slots {
		snap.Slots = append(snap.Slots, slotLogSnapSlot{NS: k.namespace, Ver: k.version, Kind: s.kind.String(), Hash: hex.EncodeToString(s.hash[:]), Blob: s.blob, Since: s.since, LastSet: s.lastSet})
	}
	sort.Slice(snap.Slots, func(i, j int) bool {
		return poolKeyLess(poolKey{snap.Slots[i].NS, snap.Slots[i].Ver}, poolKey{snap.Slots[j].NS, snap.Slots[j].Ver})
	})
	return snap
}

// load reads the latest snapshot, if any, into the state. Returns the
// sequence to consume from.
func (l *slotLog) load(ctx context.Context) (uint64, error) {
	_, data, err := l.lastSeq(ctx, slotLogSnapSubject)
	if err != nil {
		return 0, fmt.Errorf("slot log snapshot: %w", err)
	}
	if data == nil {
		return 1, nil
	}
	var m slotLogSnapMsg
	if err := json.Unmarshal(data, &m); err != nil {
		return 0, fmt.Errorf("slot log snapshot: %w", err)
	}
	raw, err := l.obj.GetBytes(ctx, m.Object)
	if err != nil {
		return 0, fmt.Errorf("slot log snapshot %s: %w", m.Object, err)
	}
	var snap slotLogSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return 0, fmt.Errorf("slot log snapshot %s: %w", m.Object, err)
	}
	slots := map[poolKey]*logSlot{}
	for _, s := range snap.Slots {
		key := poolKey{namespace: s.NS, version: s.Ver}
		b, err := l.blobWait(ctx, s.Blob)
		if err != nil {
			return 0, fmt.Errorf("slot log snapshot %s: %w", m.Object, err)
		}
		var hash [32]byte
		hb, _ := hex.DecodeString(s.Hash)
		copy(hash[:], hb)
		ls := &logSlot{kind: parseSlotKind(s.Kind), hash: hash, blob: s.Blob, since: s.Since, lastSet: s.LastSet}
		if c, err := candidateFromBlob(key, b); err == nil {
			ls.cand = c
		}
		slots[key] = ls
	}
	l.g.mu.Lock()
	for k, s := range slots {
		if s.cand != nil {
			l.g.bakeSlotIRLocked(s.cand)
		}
		l.slots[k] = s
		l.refs[s.blob] = s.lastSet
		l.names.markDirty(k.namespace)
	}
	l.applied = snap.Seq
	l.snapSeq = snap.Seq
	l.g.mu.Unlock()
	return snap.Seq + 1, nil
}

// catchUp loads the snapshot and applies every entry in the stream
// now, then keeps applying in the background until ctx ends.
func (l *slotLog) start(ctx context.Context, done chan struct{}) error {
	from, err := l.load(ctx)
	if err != nil {
		return err
	}
	last, _, err := l.lastSeq(ctx, slotLogEntrySubject)
	if err != nil {
		return fmt.Errorf("slot log: %w", err)
	}
	cons, err := l.js.OrderedConsumer(ctx, slotLogStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{slotLogEntrySubject},
		DeliverPolicy:  jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:    from,
	})
	if err != nil {
		return fmt.Errorf("slot log consumer: %w", err)
	}
	it, err := cons.Messages()
	if err != nil {
		return fmt.Errorf("slot log consumer: %w", err)
	}
	caught := make(chan struct{})
	var once sync.Once
	if last < from {
		once.Do(func() { close(caught) })
	}
	go func() {
		defer close(done)
		defer it.Stop()
		go func() { <-ctx.Done(); it.Stop() }()
		for {
			msg, err := it.Next()
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, jetstream.ErrMsgIteratorClosed) {
					return
				}
				continue
			}
			md, err := msg.Metadata()
			if err != nil {
				continue
			}
			seq := md.Sequence.Stream
			l.applyMsg(ctx, seq, msg.Data())
			if seq >= last {
				once.Do(func() { close(caught) })
			}
		}
	}()
	select {
	case <-caught:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// applyMsg decides and applies one entry.
func (l *slotLog) applyMsg(ctx context.Context, seq uint64, data []byte) {
	g := l.g
	var e slotLogEntry
	if err := json.Unmarshal(data, &e); err != nil {
		g.mu.Lock()
		l.recordVerdict(seq, fmt.Errorf("bad slot log entry: %v", err))
		l.applied = seq
		g.mu.Unlock()
		return
	}
	blobs := map[string]*schemaBlob{}
	if e.Op == "set" {
		var need []string
		g.mu.Lock()
		for _, b := range e.Bindings {
			if !l.identicalLocked(b) {
				need = append(need, b.Blob)
			}
		}
		g.mu.Unlock()
		for _, name := range need {
			b, err := l.blobWait(ctx, name)
			if err != nil {
				return // shutting down
			}
			blobs[name] = b
		}
	}
	g.mu.Lock()
	verdict, changed := l.applyLocked(seq, &e, blobs)
	// The verdict before applied moves: waitVerdict reads applied
	// to tell a verdict not yet recorded from one dropped.
	l.recordVerdict(seq, verdict)
	l.applied = seq
	snap := !l.snapping && seq-l.snapSeq >= slotLogSnapEvery && g.isJetStreamLeader()
	var s slotLogSnapshot
	if snap {
		l.snapping = true
		s = l.snapshotLocked()
	}
	g.mu.Unlock()
	if verdict != nil && e.Op == "set" {
		g.cfg.cluster.Server.Noticef("gateway: slot log %d: registration %s refused: %v", seq, e.RegID, verdict)
	}
	if len(changed) > 0 && l.onChange != nil {
		l.onChange(changed)
	}
	if snap {
		go l.writeSnapshot(ctx, s)
	}
}

// writeSnapshot publishes snap, purges the entries up to the previous
// snapshot and deletes the objects no longer referenced. Safe on any
// number of nodes at once: the snapshot message is published only
// over the one it read (expected last subject sequence), so the
// snapshots only move forward; the purge stops at the previous
// snapshot, so a node that loaded it still finds every entry after
// it.
func (l *slotLog) writeSnapshot(ctx context.Context, snap slotLogSnapshot) {
	g := l.g
	defer func() {
		g.mu.Lock()
		l.snapping = false
		g.mu.Unlock()
	}()
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	curSeq, curData, err := l.lastSeq(cctx, slotLogSnapSubject)
	if err != nil {
		return
	}
	var cur slotLogSnapMsg
	if curData != nil {
		if json.Unmarshal(curData, &cur) != nil {
			return
		}
		if cur.Seq >= snap.Seq {
			g.mu.Lock()
			if cur.Seq > l.snapSeq {
				l.snapSeq = cur.Seq
			}
			g.mu.Unlock()
			return
		}
	}
	raw, _ := json.Marshal(snap)
	name := snapObjectName(snap.Seq)
	if _, err := l.obj.PutBytes(cctx, name, raw); err != nil {
		g.cfg.cluster.Server.Warnf("gateway: slot log snapshot %d: %v", snap.Seq, err)
		return
	}
	msg, _ := json.Marshal(slotLogSnapMsg{Seq: snap.Seq, Object: name, Prev: cur.Seq})
	if _, err := l.js.Publish(cctx, slotLogSnapSubject, msg, jetstream.WithExpectLastSequencePerSubject(curSeq)); err != nil {
		return // another node published one
	}
	g.mu.Lock()
	l.snapSeq = snap.Seq
	g.mu.Unlock()
	if cur.Seq > 0 {
		if err := l.stream.Purge(cctx, jetstream.WithPurgeSubject(slotLogEntrySubject), jetstream.WithPurgeSequence(cur.Seq+1)); err != nil {
			g.cfg.cluster.Server.Warnf("gateway: slot log purge up to %d: %v", cur.Seq, err)
			return
		}
	}
	_ = l.stream.Purge(cctx, jetstream.WithPurgeSubject(slotLogSnapSubject), jetstream.WithPurgeKeep(2))
	l.gcObjects(cctx, snap, cur)
}

// gcObjects deletes the schema objects no entry still in the stream
// and no snapshot names, and snapshot objects older than prev. An
// unreferenced object younger than blobGCGrace stays: a Register puts
// its object before it appends the entry naming it.
func (l *slotLog) gcObjects(ctx context.Context, snap slotLogSnapshot, prev slotLogSnapMsg) {
	keep := map[string]bool{snapObjectName(snap.Seq): true}
	if prev.Object != "" {
		keep[prev.Object] = true
	}
	for _, s := range snap.Slots {
		keep[s.Blob] = true
	}
	l.g.mu.Lock()
	for name, seq := range l.refs {
		if seq > prev.Seq {
			keep[name] = true
		}
	}
	for _, s := range l.slots {
		keep[s.blob] = true
	}
	l.g.mu.Unlock()
	infos, err := l.obj.List(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	for _, info := range infos {
		if keep[info.Name] {
			continue
		}
		if !strings.HasPrefix(info.Name, "snap-") && now.Sub(info.ModTime) < blobGCGrace {
			continue
		}
		_ = l.obj.Delete(ctx, info.Name)
		l.bmu.Lock()
		delete(l.blobs, info.Name)
		l.bmu.Unlock()
		l.g.mu.Lock()
		if seq, ok := l.refs[info.Name]; ok && seq <= prev.Seq {
			delete(l.refs, info.Name)
		}
		l.g.mu.Unlock()
	}
}

// appendEntry publishes e and returns its sequence.
func (l *slotLog) appendEntry(ctx context.Context, e slotLogEntry) (uint64, error) {
	e.Node = l.g.nodeID()
	raw, _ := json.Marshal(e)
	ack, err := l.js.Publish(ctx, slotLogEntrySubject, raw)
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// acceptedLocked returns key's accepted slot, nil when none. Caller
// holds g.mu.
func (l *slotLog) acceptedLocked(key poolKey) *logSlot { return l.slots[key] }

// blobsEqual reports whether a value's schema bytes are the blob's.
func blobsEqual(a, b schemaBlob) bool {
	ra, _ := a.encode()
	rb, _ := b.encode()
	return bytes.Equal(ra, rb)
}
