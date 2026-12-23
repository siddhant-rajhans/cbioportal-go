package sessionstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/connstring"
)

// MongoStore keeps sessions in the MongoDB database of cBioPortal's session
// service (github.com/cBioPortal/session-service), reading and writing its
// documents directly, so the portal needs no session service in between.
//
// The layout is the session service's: one collection per session type,
// documents {_id, checksum, data, source, type, _class}, ids that are
// ObjectId hex strings stored as ObjectIds, data an embedded document, and a
// unique index on (source, type, checksum) that de-duplicates identical data.
// Every query is limited to the store's source, the portal instance name the
// session service takes from its URL (…/api/sessions/{source}/).
//
// Data is converted as the service's Document.parse does: integers that fit
// 32 bits become int32, larger ones int64, other numbers doubles. The
// checksum is Checksum (MD5 of the data's JSON with sorted keys), which
// differs from the service's MD5 of Java's Document.toString(): identical data
// saved once by each is kept twice, and both still read and update either
// document.
type MongoStore struct {
	client *mongo.Client
	db     *mongo.Database
	Source string

	indexed sync.Map // session type -> struct{}: unique index ensured
}

// mongoSessionClass is the _class Spring Data writes for the session
// service's documents.
const mongoSessionClass = "org.cbioportal.session_service.domain.Session"

// DefaultMongoDatabase is the session service's database name in its
// deployment manifests, used when neither the URI nor the setting names one.
const DefaultMongoDatabase = "session_service"

// mongoTimeout bounds one MongoDB operation.
const mongoTimeout = 15 * time.Second

// NewMongoStore connects to the MongoDB at uri; database falls back to the
// URI's database, then DefaultMongoDatabase. Connecting does not wait for the
// server, so the portal starts while MongoDB is still coming up.
func NewMongoStore(uri, database, source string) (*MongoStore, error) {
	cs, err := connstring.ParseAndValidate(uri)
	if err != nil {
		return nil, fmt.Errorf("session.mongo.uri is not a MongoDB connection string")
	}
	if source == "" {
		return nil, fmt.Errorf("session.mongo.source is empty")
	}
	if database == "" {
		database = cs.Database
	}
	if database == "" {
		database = DefaultMongoDatabase
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetTimeout(mongoTimeout))
	if err != nil {
		return nil, fmt.Errorf("session mongo: connecting: %w", err)
	}
	return &MongoStore{client: client, db: client.Database(database), Source: source}, nil
}

// Database is the name of the store's database.
func (st *MongoStore) Database() string { return st.db.Name() }

// Close disconnects from MongoDB.
func (st *MongoStore) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), mongoTimeout)
	defer cancel()
	return st.client.Disconnect(ctx)
}

func mongoCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), mongoTimeout)
}

// mongoID is how Spring Data stores a String id: as an ObjectId when it is
// 24 hex characters, else as the string.
func mongoID(id string) any {
	if oid, err := bson.ObjectIDFromHex(id); err == nil {
		return oid
	}
	return id
}

// coll returns the collection of typ with the session service's unique
// index on (source, type, checksum).
func (st *MongoStore) coll(ctx context.Context, typ string) *mongo.Collection {
	c := st.db.Collection(typ)
	if _, done := st.indexed.Load(typ); done {
		return c
	}
	_, err := c.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "source", Value: 1}, {Key: "type", Value: 1}, {Key: "checksum", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	if err != nil {
		var ce mongo.CommandError
		// An index of these keys under another name or with other options is
		// the deployment's own; keep it.
		if !(errors.As(err, &ce) && (ce.HasErrorCode(85) || ce.HasErrorCode(86))) {
			log.Printf("session mongo: index on %s: %v", typ, err)
			return c
		}
	}
	st.indexed.Store(typ, struct{}{})
	return c
}

// mongoData converts session data to the BSON document the session service
// stores: keys sorted, numbers typed as Document.parse types them.
func mongoData(data map[string]any) (bson.D, error) {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	var d bson.D
	if err := bson.UnmarshalExtJSON(raw, false, &d); err != nil {
		return nil, fmt.Errorf("session mongo: converting data: %w", err)
	}
	return d, nil
}

// mongoSession is a stored document.
type mongoSession struct {
	ID       any      `bson:"_id"`
	Checksum string   `bson:"checksum"`
	Data     bson.Raw `bson:"data"`
	Source   string   `bson:"source"`
	Type     string   `bson:"type"`
}

func (m *mongoSession) session() (*Session, error) {
	s := &Session{Checksum: m.Checksum, Source: m.Source, Type: m.Type, Data: map[string]any{}}
	switch id := m.ID.(type) {
	case bson.ObjectID:
		s.ID = id.Hex()
	case string:
		s.ID = id
	default:
		s.ID = fmt.Sprint(id)
	}
	if len(m.Data) > 0 {
		raw, err := bson.MarshalExtJSON(m.Data, false, false)
		if err != nil {
			return nil, fmt.Errorf("session mongo: reading data of %s: %w", s.ID, err)
		}
		if err := DecodeJSON(raw, &s.Data); err != nil {
			return nil, fmt.Errorf("session mongo: reading data of %s: %w", s.ID, err)
		}
	}
	return s, nil
}

func (st *MongoStore) doc(typ string, id any, data map[string]any) (bson.D, error) {
	d, err := mongoData(data)
	if err != nil {
		return nil, err
	}
	return bson.D{
		{Key: "_id", Value: id},
		{Key: "checksum", Value: Checksum(data)},
		{Key: "data", Value: d},
		{Key: "source", Value: st.Source},
		{Key: "type", Value: typ},
		{Key: "_class", Value: mongoSessionClass},
	}, nil
}

func (st *MongoStore) byID(typ, id string) bson.D {
	return bson.D{{Key: "source", Value: st.Source}, {Key: "type", Value: typ}, {Key: "_id", Value: mongoID(id)}}
}

// Get returns the session typ/id.
func (st *MongoStore) Get(typ, id string) (*Session, error) {
	ctx, cancel := mongoCtx()
	defer cancel()
	var m mongoSession
	err := st.db.Collection(typ).FindOne(ctx, st.byID(typ, id)).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("session mongo: get %s/%s: %w", typ, id, err)
	}
	return m.session()
}

// Create stores data under a new id, or answers the id of a session of the
// same type with identical data (the same checksum).
func (st *MongoStore) Create(typ string, data map[string]any) (string, error) {
	ctx, cancel := mongoCtx()
	defer cancel()
	c := st.coll(ctx, typ)
	sum := Checksum(data)
	var m mongoSession
	err := c.FindOne(ctx, bson.D{{Key: "source", Value: st.Source}, {Key: "type", Value: typ}, {Key: "checksum", Value: sum}}).Decode(&m)
	if err == nil {
		s, err := m.session()
		if err != nil {
			return "", err
		}
		return s.ID, nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return "", fmt.Errorf("session mongo: create %s: %w", typ, err)
	}
	oid := bson.NewObjectID()
	doc, err := st.doc(typ, oid, data)
	if err != nil {
		return "", err
	}
	if _, err := c.InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			// Saved concurrently: answer that session.
			if err := c.FindOne(ctx, bson.D{{Key: "source", Value: st.Source}, {Key: "type", Value: typ}, {Key: "checksum", Value: sum}}).Decode(&m); err == nil {
				if s, err := m.session(); err == nil {
					return s.ID, nil
				}
			}
		}
		return "", fmt.Errorf("session mongo: create %s: %w", typ, err)
	}
	return oid.Hex(), nil
}

// Insert stores data under id; a taken id or identical data is ErrConflict.
func (st *MongoStore) Insert(typ, id string, data map[string]any) error {
	ctx, cancel := mongoCtx()
	defer cancel()
	c := st.coll(ctx, typ)
	doc, err := st.doc(typ, mongoID(id), data)
	if err != nil {
		return err
	}
	if _, err := c.InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrConflict
		}
		return fmt.Errorf("session mongo: insert %s/%s: %w", typ, id, err)
	}
	return nil
}

// Update replaces the data (and checksum) of session typ/id. Data identical
// to another session's is ErrConflict.
func (st *MongoStore) Update(typ, id string, data map[string]any) error {
	ctx, cancel := mongoCtx()
	defer cancel()
	d, err := mongoData(data)
	if err != nil {
		return err
	}
	res, err := st.coll(ctx, typ).UpdateOne(ctx, st.byID(typ, id), bson.D{{Key: "$set", Value: bson.D{
		{Key: "data", Value: d},
		{Key: "checksum", Value: Checksum(data)},
	}}})
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return ErrConflict
		}
		return fmt.Errorf("session mongo: update %s/%s: %w", typ, id, err)
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// Remove deletes session typ/id.
func (st *MongoStore) Remove(typ, id string) error {
	ctx, cancel := mongoCtx()
	defer cancel()
	res, err := st.db.Collection(typ).DeleteOne(ctx, st.byID(typ, id))
	if err != nil {
		return fmt.Errorf("session mongo: remove %s/%s: %w", typ, id, err)
	}
	if res.DeletedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// Find answers the sessions of a type matching f, with the filter the
// session service runs for the portal's queries (Filter.MongoQuery, limited
// to the store's source), in id order.
func (st *MongoStore) Find(typ string, f Filter) ([]*Session, error) {
	ctx, cancel := mongoCtx()
	defer cancel()
	q := f.MongoQuery()
	q["source"] = st.Source
	cur, err := st.db.Collection(typ).Find(ctx, q, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("session mongo: find %s: %w", typ, err)
	}
	defer cur.Close(ctx)
	out := []*Session{}
	for cur.Next(ctx) {
		var m mongoSession
		if err := cur.Decode(&m); err != nil {
			return nil, fmt.Errorf("session mongo: find %s: %w", typ, err)
		}
		s, err := m.session()
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := cur.Err(); err != nil {
		return nil, fmt.Errorf("session mongo: find %s: %w", typ, err)
	}
	return out, nil
}
