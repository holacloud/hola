package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ---- identity (lambdas /me) ----

// Me is the identity the platform sees for the credentials.
type Me struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	ProjectID string `json:"project_id"`
	Email     string `json:"email,omitempty"`
	Nick      string `json:"nick,omitempty"`
}

// Me returns the identity of the credentials (lambdas GET /me: cheap and
// authenticated through Glue).
func (c *Client) Me(ctx context.Context) (*Me, error) {
	var me Me
	if _, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodGet, Path: "/me"}, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

// ---- lambdas ----

// Lambda as returned by the lambdas API.
type Lambda struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Code     string `json:"code,omitempty"`
	Language string `json:"language,omitempty"`
}

// LambdaInput is the body of create (all fields) and modify (the changed ones).
type LambdaInput struct {
	Name     *string `json:"name,omitempty"`
	Method   *string `json:"method,omitempty"`
	Path     *string `json:"path,omitempty"`
	Code     *string `json:"code,omitempty"`
	Language *string `json:"language,omitempty"`
}

func (c *Client) ListLambdas(ctx context.Context) ([]Lambda, error) {
	var out []Lambda
	_, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodGet, Path: "/api/v0/lambdas"}, &out)
	return out, err
}

func (c *Client) GetLambda(ctx context.Context, id string) (*Lambda, error) {
	var out Lambda
	_, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodGet, Path: "/api/v0/lambdas/" + url.PathEscape(id)}, &out)
	return &out, err
}

func (c *Client) CreateLambda(ctx context.Context, in LambdaInput) (*Lambda, error) {
	var out Lambda
	_, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodPost, Path: "/api/v0/lambdas", Body: in}, &out)
	return &out, err
}

func (c *Client) ModifyLambda(ctx context.Context, id string, in LambdaInput) (*Lambda, error) {
	var out Lambda
	_, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodPatch, Path: "/api/v0/lambdas/" + url.PathEscape(id), Body: in}, &out)
	return &out, err
}

func (c *Client) DeleteLambda(ctx context.Context, id string) error {
	_, err := c.Do(ctx, Request{Service: ServiceLambda, Method: http.MethodDelete, Path: "/api/v0/lambdas/" + url.PathEscape(id)}, nil)
	return err
}

// ---- inceptiondb ----

type Database struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Collection struct {
	Name string `json:"name"`
}

// Index is an inceptiondb index with its options flattened (map: field,
// sparse; btree: fields, sparse, unique; fts: field; pk: paths).
type Index struct {
	Name   string     `json:"name"`
	Type   string     `json:"type"`
	Field  string     `json:"field,omitempty"`
	Fields []string   `json:"fields,omitempty"`
	Sparse bool       `json:"sparse,omitempty"`
	Unique bool       `json:"unique,omitempty"`
	Paths  [][]string `json:"paths,omitempty"`
}

func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	var out []Database
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodGet, Path: "/v1/databases"}, &out)
	return out, err
}

func (c *Client) CreateDatabase(ctx context.Context, name string) (*Database, error) {
	var out Database
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: "/v1/databases", Body: map[string]string{"name": name}}, &out)
	return &out, err
}

func (c *Client) DeleteDatabase(ctx context.Context, id string) error {
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodDelete, Path: "/v1/databases/" + url.PathEscape(id)}, nil)
	return err
}

func dbPath(db string) string { return "/v1/databases/" + url.PathEscape(db) + "/collections" }

func (c *Client) ListCollections(ctx context.Context, db string) ([]Collection, error) {
	var out []Collection
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodGet, Path: dbPath(db)}, &out)
	return out, err
}

func (c *Client) CreateCollection(ctx context.Context, db, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db), Body: map[string]string{"name": name}}, nil)
	return err
}

func (c *Client) DropCollection(ctx context.Context, db, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db) + "/" + url.PathEscape(name) + ":dropCollection"}, nil)
	return err
}

func (c *Client) ListIndexes(ctx context.Context, db, collection string) ([]Index, error) {
	var out []Index
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db) + "/" + url.PathEscape(collection) + ":listIndexes"}, &out)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

// CreateIndex sends only the options of the index type.
func (c *Client) CreateIndex(ctx context.Context, db, collection string, ix Index) error {
	body := map[string]any{"name": ix.Name, "type": ix.Type}
	switch ix.Type {
	case "map":
		body["field"] = ix.Field
		body["sparse"] = ix.Sparse
	case "btree":
		body["fields"] = ix.Fields
		body["sparse"] = ix.Sparse
		body["unique"] = ix.Unique
	case "fts":
		body["field"] = ix.Field
	case "pk":
		body["paths"] = ix.Paths
	}
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db) + "/" + url.PathEscape(collection) + ":createIndex", Body: body}, nil)
	return err
}

func (c *Client) DropIndex(ctx context.Context, db, collection, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db) + "/" + url.PathEscape(collection) + ":dropIndex", Body: map[string]string{"name": name}}, nil)
	return err
}

// Find runs an inceptiondb find on a collection (body: filter, index, skip,
// limit... as inceptiondb takes them) and returns at most max documents. At
// most maxBytes of the response are read: truncated tells whether documents
// were left out because of that limit.
func (c *Client) Find(ctx context.Context, db, collection string, body map[string]any, max int, maxBytes int64) (docs []json.RawMessage, truncated bool, err error) {
	r := Request{Service: ServiceInceptionDB, Method: http.MethodPost, Path: dbPath(db) + "/" + url.PathEscape(collection) + ":find", Body: body}
	rc, err := c.Open(ctx, r)
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	lr := &io.LimitedReader{R: rc, N: maxBytes}
	dec := json.NewDecoder(lr)
	docs = []json.RawMessage{}
	for len(docs) < max {
		var doc json.RawMessage
		err := dec.Decode(&doc)
		if err == io.EOF {
			return docs, false, nil
		}
		if err != nil {
			if lr.N <= 0 {
				return docs, true, nil
			}
			return docs, false, &Error{Code: "bad_response", Message: fmt.Sprintf("decode documents: %v", err), Service: r.Service, Request: c.describe(r)}
		}
		docs = append(docs, doc)
	}
	return docs, false, nil
}

// ---- files ----

type Bucket struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type File struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	HashSha256 string `json:"hash_sha256"`
	MimeType   string `json:"mime_type"`
	Status     string `json:"status"`
}

func (c *Client) ListBuckets(ctx context.Context) ([]Bucket, error) {
	var out []Bucket
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodGet, Path: "/v1/buckets"}, &out)
	return out, err
}

func (c *Client) CreateBucket(ctx context.Context, name string) (*Bucket, error) {
	var out Bucket
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodPost, Path: "/v1/buckets", Body: map[string]string{"name": name}}, &out)
	return &out, err
}

// ListFiles lists the files of a bucket whose name starts with prefix.
func (c *Client) ListFiles(ctx context.Context, bucket, prefix string) ([]File, error) {
	var out []File
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodGet, Path: "/v1/buckets/" + url.PathEscape(bucket) + "/list/" + PathEscape(prefix)}, &out)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func filePath(bucket, name string) string {
	return "/v1/buckets/" + url.PathEscape(bucket) + "/files/" + PathEscape(name)
}

func (c *Client) PutFile(ctx context.Context, bucket, name, contentType string, data []byte) error {
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodPut, Path: filePath(bucket, name), Body: data, ContentType: contentType}, nil)
	return err
}

func (c *Client) DeleteFile(ctx context.Context, bucket, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodDelete, Path: filePath(bucket, name)}, nil)
	return err
}

func (c *Client) GetFile(ctx context.Context, bucket, name string) ([]byte, error) {
	_, body, err := c.DoRaw(ctx, Request{Service: ServiceFiles, Method: http.MethodGet, Path: filePath(bucket, name)})
	return body, err
}

// ---- projects ----

// Project keeps the routers as raw JSON so that routers the CLI does not
// manage are sent back untouched.
type Project struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Routers []json.RawMessage `json:"routers"`
	// App is the `project:` of the last deploy ("" when none was recorded).
	App string `json:"app,omitempty"`
}

// SetProjectApp records the app deployed in the project.
func (c *Client) SetProjectApp(ctx context.Context, id, app string) error {
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodPut, Path: "/v0/projects/" + url.PathEscape(id) + "/app", Body: map[string]string{"name": app}}, nil)
	return err
}

func (c *Client) GetProject(ctx context.Context, id string) (*Project, error) {
	var out Project
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodGet, Path: "/v0/projects/" + url.PathEscape(id)}, &out)
	return &out, err
}

func (c *Client) PatchRouters(ctx context.Context, id string, routers []json.RawMessage) (*Project, error) {
	if routers == nil {
		routers = []json.RawMessage{}
	}
	var out Project
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodPatch, Path: "/v0/projects/" + url.PathEscape(id) + "/routers", Body: map[string]any{"routers": routers}}, &out)
	return &out, err
}

// ---- project config and secrets (Glue) ----

// ConfigValue is a project config entry.
type ConfigValue struct {
	Value     string    `json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SecretInfo is a project secret: Glue never returns its value.
type SecretInfo struct {
	UpdatedAt time.Time `json:"updated_at"`
}

// ProjectConfig is GET /v0/projects/{id}/config.
type ProjectConfig struct {
	Config  map[string]ConfigValue `json:"config"`
	Secrets map[string]SecretInfo  `json:"secrets"`
}

// LastUpdate is the newest updated_at of config and secrets (zero when
// empty).
func (pc *ProjectConfig) LastUpdate() time.Time {
	var t time.Time
	if pc == nil {
		return t
	}
	for _, v := range pc.Config {
		if v.UpdatedAt.After(t) {
			t = v.UpdatedAt
		}
	}
	for _, v := range pc.Secrets {
		if v.UpdatedAt.After(t) {
			t = v.UpdatedAt
		}
	}
	return t
}

func projectConfigPath(projectID, kind, name string) string {
	p := "/v0/projects/" + url.PathEscape(projectID) + "/" + kind
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	return p
}

func (c *Client) GetProjectConfig(ctx context.Context, projectID string) (*ProjectConfig, error) {
	out := ProjectConfig{}
	if _, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodGet, Path: projectConfigPath(projectID, "config", "")}, &out); err != nil {
		return nil, err
	}
	if out.Config == nil {
		out.Config = map[string]ConfigValue{}
	}
	if out.Secrets == nil {
		out.Secrets = map[string]SecretInfo{}
	}
	return &out, nil
}

func (c *Client) SetProjectConfig(ctx context.Context, projectID, name, value string) error {
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodPut, Path: projectConfigPath(projectID, "config", name), Body: map[string]string{"value": value}}, nil)
	return err
}

func (c *Client) DeleteProjectConfig(ctx context.Context, projectID, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodDelete, Path: projectConfigPath(projectID, "config", name)}, nil)
	return err
}

// SetProjectSecret stores a secret value (write-only: never read back).
func (c *Client) SetProjectSecret(ctx context.Context, projectID, name, value string) error {
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodPut, Path: projectConfigPath(projectID, "secrets", name), Body: map[string]string{"value": value}}, nil)
	return err
}

func (c *Client) DeleteProjectSecret(ctx context.Context, projectID, name string) error {
	_, err := c.Do(ctx, Request{Service: ServiceProjects, Method: http.MethodDelete, Path: projectConfigPath(projectID, "secrets", name)}, nil)
	return err
}

// ---- instantlogs ----

// LoggerID is the id of the project logger: "logger-<uuid>" for the project
// "project-<uuid>" (a project id without that prefix is used as is).
func LoggerID(projectID string) string {
	return "logger-" + strings.TrimPrefix(projectID, "project-")
}

// LegacyLoggerID is the id of the project logger in instantlogs before the
// short ids (2026-12). Newer instantlogs accept it as an alias.
func LegacyLoggerID(projectID string) string { return "logger-project-" + projectID }

// FilterLogs opens GET /v1/loggers/{id}/filter (lines matching every regex;
// follow keeps the stream open) on the project logger. If instantlogs does
// not know the short id (it predates it), it retries with the legacy one.
func (c *Client) FilterLogs(ctx context.Context, projectID string, regex []string, follow bool) (io.ReadCloser, error) {
	q := url.Values{}
	for _, r := range regex {
		q.Add("regex", r)
	}
	if follow {
		q.Set("follow", "1")
	}
	open := func(loggerID string) (io.ReadCloser, error) {
		return c.Open(ctx, Request{Service: ServiceLogs, Method: http.MethodGet, Path: "/v1/loggers/" + url.PathEscape(loggerID) + "/filter", Query: q})
	}
	body, err := open(LoggerID(projectID))
	if !isLoggerNotFound(err) {
		return body, err
	}
	legacy, legacyErr := open(LegacyLoggerID(projectID))
	if isLoggerNotFound(legacyErr) {
		return nil, err // not there either: report the canonical id
	}
	return legacy, legacyErr
}

// isLoggerNotFound: instantlogs does not have the logger. It answers 404,
// or 500 with "logger '...' not found" before the short logger ids.
func isLoggerNotFound(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Status == http.StatusNotFound ||
		e.Status == http.StatusInternalServerError && strings.Contains(e.Message, "not found")
}

// DeleteBucket deletes a bucket (files does not delete its files: empty it
// first).
func (c *Client) DeleteBucket(ctx context.Context, id string) error {
	_, err := c.Do(ctx, Request{Service: ServiceFiles, Method: http.MethodDelete, Path: "/v1/buckets/" + url.PathEscape(id)}, nil)
	return err
}
