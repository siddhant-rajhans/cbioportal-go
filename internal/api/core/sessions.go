package core

import (
	"encoding/json"
	"log"
	"os"
	"strings"

	"github.com/cbioportal/cbioportal-go/internal/api/sessionstore"
)

// ConfigureSessions selects the session store, first match wins:
//
//  1. cBioPortal's session service when session.service.url is set, with
//     basic authentication when session.service.password is.
//  2. The session service's MongoDB database, read and written directly,
//     when session.mongo.uri is set: database session.mongo.database (else
//     the URI's, else session_service), sessions of portal instance
//     session.mongo.source (default public_portal, the last segment of the
//     session service URL).
//  3. The built-in store (SESSION_STORE_FILE).
//
// The session.service.* and session.mongo.* properties fall back to the
// environment variables SESSION_SERVICE_URL, SESSION_SERVICE_USER,
// SESSION_SERVICE_PASSWORD, SESSION_MONGO_URI, SESSION_MONGO_DATABASE and
// SESSION_MONGO_SOURCE, as Spring's relaxed binding reads them for Java.
func (s *State) ConfigureSessions() error {
	prop := func(key, env string) string {
		if v := s.Props[key]; strings.TrimSpace(v) != "" {
			return v
		}
		return os.Getenv(env)
	}
	base := strings.TrimSpace(prop("session.service.url", "SESSION_SERVICE_URL"))
	mongoURI := strings.TrimSpace(prop("session.mongo.uri", "SESSION_MONGO_URI"))
	if base == "" && mongoURI != "" {
		source := strings.TrimSpace(prop("session.mongo.source", "SESSION_MONGO_SOURCE"))
		if source == "" {
			source = "public_portal"
		}
		st, err := sessionstore.NewMongoStore(mongoURI,
			strings.TrimSpace(prop("session.mongo.database", "SESSION_MONGO_DATABASE")), source)
		if err != nil {
			return err
		}
		s.Sessions = st
		log.Printf("sessions: MongoDB %s, database %s, source %s", sessionstore.RedactURL(mongoURI), st.Database(), st.Source)
		if s.Opts.SessionStoreFile != "" {
			log.Print("sessions: --session-store is ignored with session.mongo.uri")
		}
		return nil
	}
	if base == "" {
		s.SessionStore()
		if f := s.Opts.SessionStoreFile; f != "" {
			log.Printf("sessions: built-in store, persisted to %s", f)
		} else {
			log.Print("sessions: built-in store, in memory")
		}
		return nil
	}
	st, err := sessionstore.NewRemoteStore(base,
		prop("session.service.user", "SESSION_SERVICE_USER"),
		prop("session.service.password", "SESSION_SERVICE_PASSWORD"))
	if err != nil {
		return err
	}
	s.Sessions = st
	auth := ""
	if st.Password != "" {
		auth = " (basic authentication)"
	}
	log.Printf("sessions: session service %s%s", sessionstore.RedactURL(base), auth)
	if mongoURI != "" {
		log.Print("sessions: session.mongo.uri is ignored with a session service")
	}
	if s.Opts.SessionStoreFile != "" {
		log.Print("sessions: --session-store is ignored with a session service")
	}
	return nil
}

// SessionStore returns the session store, the built-in one
// (Opts.SessionStoreFile) unless ConfigureSessions set one.
func (s *State) SessionStore() sessionstore.Store {
	s.sessionsOnce.Do(func() {
		if s.Sessions == nil {
			s.Sessions = sessionstore.NewMemoryStore(s.Opts.SessionStoreFile)
		}
	})
	return s.Sessions
}

// SessionData returns the stored `data` JSON of session (typ, id).
func (s *State) SessionData(typ, id string) (json.RawMessage, bool) {
	sess, err := s.SessionStore().Get(typ, id)
	if err != nil {
		sessionstore.LogError(err)
		return nil, false
	}
	raw, err := json.Marshal(sess.Data)
	if err != nil {
		return nil, false
	}
	return raw, true
}
