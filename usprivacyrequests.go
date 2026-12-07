// Package usprivacyrequests is US state privacy consumer requests for Laravel for Go: open a
// request with the consumer's state, whose law (laravel-go-us-privacy) sets the deadline, its one
// extension and the appeal window; authenticate the requester, fulfil access and portability (a
// JSON export on a disk) or deletion (the privacy engine's anonymization) on its own, answer the
// others by hand, handle appeals of refusals and list overdue requests and appeals
// (us-privacy:requests-overdue). Opt-outs need no authentication: see
// laravel-go-us-privacy-opt-out.
package usprivacyrequests

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/storage"

	"github.com/jeffersongoncalves/laravel-go-privacy"
	usprivacy "github.com/jeffersongoncalves/laravel-go-us-privacy"
)

// RequestType is a consumer right handled as an authenticated request under the state laws.
type RequestType string

const (
	// Access confirms processing and gives access to the data.
	Access RequestType = "access"
	// Correct is not in Utah and Iowa.
	Correct RequestType = "correct"
	Delete  RequestType = "delete"
	// Portability is a portable, readily usable copy.
	Portability RequestType = "portability"
	// ThirdParties is the list of specific third parties (Oregon, Delaware, Minnesota, Maryland).
	ThirdParties RequestType = "third_parties"
	// Profiling questions the result of profiling (Minnesota).
	Profiling RequestType = "profiling"
)

// RequestTypes are every type.
var RequestTypes = []RequestType{Access, Correct, Delete, Portability, ThirdParties, Profiling}

// IsAutomatic reports the types Fulfil handles on its own; the others are answered by hand, then
// Complete.
func (t RequestType) IsAutomatic() bool { return t == Access || t == Delete || t == Portability }

// Right is the right in the state rules (StateRules.Rights).
func (t RequestType) Right() string {
	switch t {
	case ThirdParties:
		return "list_third_parties"
	case Profiling:
		return "question_profiling"
	}
	return string(t)
}

// Statuses.
const (
	Pending = "pending"
	// Appealed: the consumer appealed the refusal and waits for the decision.
	Appealed  = "appealed"
	Completed = "completed"
	Rejected  = "rejected"
)

// Request is a consumer request.
type Request struct {
	ID             int64
	SubjectType    *string
	SubjectID      *string
	RequesterName  *string
	RequesterEmail *string
	Type           RequestType
	// Status is Pending, Appealed, Completed or Rejected.
	Status string
	// State is the consumer's two-letter state: its law sets the deadlines and the appeal (nil =
	// unknown, the fallback rules).
	State            *string
	Details          *string
	Response         *string
	ExportPath       *string
	DueAt            time.Time
	ExtendedAt       *time.Time
	ExtensionReason  *string
	VerifiedAt       *time.Time
	CompletedAt      *time.Time
	AppealedAt       *time.Time
	AppealReason     *string
	AppealDueAt      *time.Time
	AppealExtendedAt *time.Time
	// AppealResult is granted or denied.
	AppealResult    *string
	AppealResponse  *string
	AppealDecidedAt *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (Request) TableName() string { return "us_privacy_consumer_requests" }

func (r Request) IsOpen() bool     { return r.Status == Pending || r.Status == Appealed }
func (r Request) IsVerified() bool { return r.VerifiedAt != nil }

// IsOverdue reports a pending request past its deadline at now.
func (r Request) IsOverdue(now time.Time) bool { return r.Status == Pending && r.DueAt.Before(now) }

// IsAppealOverdue reports an appeal past its decision deadline at now.
func (r Request) IsAppealOverdue(now time.Time) bool {
	return r.Status == Appealed && r.AppealDueAt != nil && r.AppealDueAt.Before(now)
}

// Subject is the consumer, once known.
func (r Request) Subject() (privacy.Subject, bool) {
	if r.SubjectType == nil || r.SubjectID == nil {
		return privacy.Subject{}, false
	}
	return privacy.Subject{Kind: *r.SubjectType, ID: *r.SubjectID}, true
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Rules are the law of the consumer's state in force today, or the UnknownState fallback when
// the state is unknown; false when no law applies.
func (r Request) Rules(ctx context.Context) (usprivacy.StateRules, bool) {
	return usprivacy.From(ctx).RulesFor(deref(r.State), date.Now(ctx).UTC())
}

// IsRightGranted reports whether the consumer's state law grants this right (you may still honor
// it voluntarily).
func (r Request) IsRightGranted(ctx context.Context) bool {
	rules, ok := r.Rules(ctx)
	return ok && rules.HasRight(r.Type.Right())
}

// Requester is who asks, when not (yet) a known user.
type Requester struct{ Name, Email, Details string }

// Related says that rows of the privacy model Model whose Column holds the subject's id belong
// to the subject too. Key is the model's key column (default id).
type Related struct{ Model, Column, Key string }

// Config is from US_PRIVACY_REQUESTS_*.
type Config struct {
	// FallbackDays (US_PRIVACY_REQUESTS_FALLBACK_DAYS, default 45) is the deadline only for a
	// state without a law in force. The others follow their state law.
	FallbackDays int
	// Disk: US_PRIVACY_REQUESTS_DISK (the default disk when empty); Directory:
	// US_PRIVACY_REQUESTS_DIRECTORY (us-privacy/requests). Keep it private: the file holds the
	// consumer's personal data.
	Disk, Directory string
	Related         []Related
}

// DefaultConfig is 45 fallback days on the default disk.
func DefaultConfig() Config { return Config{FallbackDays: 45, Directory: "us-privacy/requests"} }

// Package registers the us_privacy_consumer_requests migration and us-privacy:requests-overdue.
// Register usprivacy.New too.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: DefaultConfig()}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads US_PRIVACY_REQUESTS_*, adds the migration, the command and the service.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{FallbackDays: env.Int("US_PRIVACY_REQUESTS_FALLBACK_DAYS", 45),
		Disk: env.String("US_PRIVACY_REQUESTS_DISK", ""), Directory: env.String("US_PRIVACY_REQUESTS_DIRECTORY", "us-privacy/requests")}
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(OverdueCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

// Open opens a request. The deadline follows the law of the consumer's state (a two-letter code;
// "" = unknown: the UnknownState fallback, by default the strictest rules). subject may be nil.
func (p *Package) Open(ctx context.Context, kind RequestType, subject *privacy.Subject, requester Requester, state string) (Request, error) {
	state = strings.ToUpper(state)
	r := Request{Type: kind, Status: Pending, State: opt(state), RequesterName: opt(requester.Name),
		RequesterEmail: opt(requester.Email), Details: opt(requester.Details)}
	if rules, ok := r.Rules(ctx); ok {
		r.DueAt = rules.RequestDeadline(now(ctx), false)
	} else {
		r.DueAt = now(ctx).AddDate(0, 0, p.config.FallbackDays)
	}
	if subject != nil {
		r.SubjectType, r.SubjectID = &subject.Kind, &subject.ID
	}
	err := model.Create(ctx, &r)
	return r, err
}

// Verify marks the requester's identity as authenticated, attaching subject when not nil.
// Required before Fulfil: never export or erase on an unauthenticated request.
func (p *Package) Verify(ctx context.Context, r *Request, subject *privacy.Subject) error {
	values := db.Values{"verified_at": now(ctx)}
	if subject != nil {
		values["subject_type"], values["subject_id"] = subject.Kind, subject.ID
	}
	return model.Update(ctx, r, values)
}

func closed(r *Request) error {
	if r.IsOpen() {
		return nil
	}
	return fmt.Errorf("usprivacyrequests: request [%d] is already closed", r.ID)
}

// Extend pushes the deadline back once by the state's extension (45 days) when reasonably
// necessary. Tell the consumer, with the reason, within the initial period. It fails for a closed,
// already extended or past due request.
func (p *Package) Extend(ctx context.Context, r *Request, reason string) error {
	if r.Status != Pending || r.ExtendedAt != nil {
		return fmt.Errorf("usprivacyrequests: request [%d] is closed or was already extended", r.ID)
	}
	if r.DueAt.Before(now(ctx)) {
		return fmt.Errorf("usprivacyrequests: request [%d] is past its deadline: extend it within the initial period", r.ID)
	}
	days := 45
	if rules, ok := r.Rules(ctx); ok {
		days = rules.ExtensionDays
	}
	return model.Update(ctx, r, db.Values{"due_at": r.DueAt.AddDate(0, 0, days), "extended_at": now(ctx), "extension_reason": reason})
}

// Fulfil handles an automatic request (access and portability: export to a file; delete:
// anonymize), then completes it. It fails for a closed, unverified or by-hand request, or one
// without a subject.
func (p *Package) Fulfil(ctx context.Context, r *Request, response string) error {
	if err := closed(r); err != nil {
		return err
	}
	if !r.IsVerified() {
		return fmt.Errorf("usprivacyrequests: verify the requester's identity before fulfilling request [%d]", r.ID)
	}
	if !r.Type.IsAutomatic() {
		return fmt.Errorf("usprivacyrequests: requests of type [%s] are answered by hand: call Complete when done", r.Type)
	}
	subject, ok := r.Subject()
	if !ok {
		return fmt.Errorf("usprivacyrequests: request [%d] has no consumer: pass one to Verify", r.ID)
	}
	if r.Type == Delete {
		if _, err := p.Erase(ctx, subject); err != nil {
			return err
		}
	} else {
		path, err := p.ExportToFile(ctx, subject, fmt.Sprintf("request-%d.json", r.ID))
		if err != nil {
			return err
		}
		if err := model.Update(ctx, r, db.Values{"export_path": path}); err != nil {
			return err
		}
	}
	return closeAs(ctx, r, Completed, response)
}

// Complete closes a request answered by hand.
func (p *Package) Complete(ctx context.Context, r *Request, response string) error {
	if err := closed(r); err != nil {
		return err
	}
	return closeAs(ctx, r, Completed, response)
}

// Reject refuses a request. Tell the consumer why and, where their state has one, how to appeal.
func (p *Package) Reject(ctx context.Context, r *Request, reason string) error {
	if err := closed(r); err != nil {
		return err
	}
	return closeAs(ctx, r, Rejected, reason)
}

func closeAs(ctx context.Context, r *Request, status, response string) error {
	return model.Update(ctx, r, db.Values{"status": status, "response": opt(response), "completed_at": now(ctx)})
}

// Appeal records the consumer's appeal of a refusal (or a partial answer). Every state but Utah
// and Iowa requires an appeal process; the decision is due within the state's window (45 or 60
// days). It fails for a request not answered yet, already appealed, or whose state has no
// appeals.
func (p *Package) Appeal(ctx context.Context, r *Request, reason string) error {
	if (r.Status != Rejected && r.Status != Completed) || r.AppealedAt != nil {
		return fmt.Errorf("usprivacyrequests: request [%d] is not answered yet or was already appealed", r.ID)
	}
	at := now(ctx)
	rules, ok := r.Rules(ctx)
	due, has := rules.AppealDeadline(at, false)
	if !ok || !has {
		return fmt.Errorf("usprivacyrequests: the law of [%s] has no appeal process", cmp.Or(deref(r.State), "-"))
	}
	return model.Update(ctx, r, db.Values{"status": Appealed, "appealed_at": at, "appeal_reason": opt(reason), "appeal_due_at": due})
}

// ExtendAppeal extends the appeal decision once where the state allows it (Colorado, Oregon,
// Minnesota). It fails without a pending appeal, when already extended, not allowed or past due.
func (p *Package) ExtendAppeal(ctx context.Context, r *Request, reason string) error {
	if r.Status != Appealed || r.AppealDueAt == nil {
		return fmt.Errorf("usprivacyrequests: request [%d] has no pending appeal", r.ID)
	}
	rules, _ := r.Rules(ctx)
	if r.AppealExtendedAt != nil || rules.AppealExtensionDays == 0 {
		return fmt.Errorf("usprivacyrequests: the appeal of request [%d] cannot be extended", r.ID)
	}
	if r.AppealDueAt.Before(now(ctx)) {
		return fmt.Errorf("usprivacyrequests: the appeal of request [%d] is past its deadline", r.ID)
	}
	reasons := strings.TrimSpace(deref(r.ExtensionReason) + "\nAppeal: " + reason)
	return model.Update(ctx, r, db.Values{"appeal_due_at": r.AppealDueAt.AddDate(0, 0, rules.AppealExtensionDays),
		"appeal_extended_at": now(ctx), "extension_reason": reasons})
}

// DecideAppeal decides the appeal in writing, with the reasons. Granted: the request is pending
// again, to be answered by the appeal deadline. Denied: it closes; the response must tell the
// consumer how to contact their attorney general to submit a complaint.
func (p *Package) DecideAppeal(ctx context.Context, r *Request, granted bool, response string) error {
	if r.Status != Appealed {
		return fmt.Errorf("usprivacyrequests: request [%d] has no pending appeal", r.ID)
	}
	at := now(ctx)
	values := db.Values{"appeal_result": "denied", "appeal_response": response, "appeal_decided_at": at,
		"status": Rejected, "completed_at": at}
	if granted {
		due := at
		if r.AppealDueAt != nil {
			due = *r.AppealDueAt
		}
		values["appeal_result"], values["status"], values["due_at"], values["completed_at"] = "granted", Pending, due, nil
	}
	return model.Update(ctx, r, values)
}

// Record is one record of a subject: a privacy model name and its key.
type Record struct {
	Model string
	ID    any
}

// key is the id as the column most likely holds it: an integer when it parses as one.
func key(id string) any {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		return n
	}
	return id
}

// Records lists every record of the subject: its own row when its kind is a privacy model, plus
// the Related models' rows pointing at it.
func (p *Package) Records(ctx context.Context, subject privacy.Subject) ([]Record, error) {
	engine := privacy.From(ctx)
	var found []Record
	if _, err := engine.Export(ctx, subject.Kind, key(subject.ID)); err == nil {
		found = append(found, Record{subject.Kind, key(subject.ID)})
	} else if !errors.Is(err, privacy.ErrUnknownModel) && !db.IsNotFound(err) {
		return nil, err
	}
	tables := map[string]string{}
	for _, row := range engine.Inventory() {
		tables[row["model"]] = row["table"]
	}
	for _, rel := range p.config.Related {
		table, ok := tables[rel.Model]
		if !ok {
			return nil, fmt.Errorf("%w %q: declare it in privacy.Config.Models", privacy.ErrUnknownModel, rel.Model)
		}
		column := cmp.Or(rel.Key, "id")
		ids, err := db.Table(table).Where(rel.Column, "=", key(subject.ID)).OrderBy(column).Pluck[any](ctx, column)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			found = append(found, Record{rel.Model, id})
		}
	}
	return found, nil
}

// Export returns the consumer's declared personal data (access and portability), grouped by
// privacy model: {"User": [{..}], "Order": [..]}.
func (p *Package) Export(ctx context.Context, subject privacy.Subject) (map[string][]map[string]any, error) {
	records, err := p.Records(ctx, subject)
	if err != nil {
		return nil, err
	}
	data := map[string][]map[string]any{}
	for _, r := range records {
		row, err := privacy.From(ctx).Export(ctx, r.Model, r.ID)
		if err != nil {
			return nil, err
		}
		data[r.Model] = append(data[r.Model], row)
	}
	return data, nil
}

// ExportToFile writes Export as indented JSON at <Directory>/<filename> on the configured disk
// and returns the path.
func (p *Package) ExportToFile(ctx context.Context, subject privacy.Subject, filename string) (string, error) {
	data, err := p.Export(ctx, subject)
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return "", err
	}
	path := strings.Trim(p.config.Directory, "/") + "/" + filename
	disk := storage.From(ctx)
	if p.config.Disk != "" {
		disk = disk.Disk(p.config.Disk)
	}
	return path, disk.Put(ctx, path, b)
}

// Erase anonymizes every record of the subject (each field's strategy, Keep columns stay for the
// exceptions to deletion; tombstoned and audited by the engine) and returns how many records.
func (p *Package) Erase(ctx context.Context, subject privacy.Subject) (int, error) {
	records, err := p.Records(ctx, subject)
	if err != nil {
		return 0, err
	}
	for _, r := range records {
		if _, err := privacy.From(ctx).Anonymize(ctx, r.Model, r.ID); err != nil {
			return 0, err
		}
	}
	return len(records), nil
}

// Overdue returns the pending requests past their deadline, oldest first.
func Overdue(ctx context.Context) ([]Request, error) {
	return model.Query[Request]().WhereEq("status", Pending).Where("due_at", "<", now(ctx)).OrderBy("due_at").Get(ctx)
}

// AppealOverdue returns the appeals past their decision deadline, oldest first.
func AppealOverdue(ctx context.Context) ([]Request, error) {
	return model.Query[Request]().WhereEq("status", Appealed).Where("appeal_due_at", "<", now(ctx)).OrderBy("appeal_due_at").Get(ctx)
}

// OverdueCommand is us-privacy:requests-overdue.
type OverdueCommand struct{}

func (OverdueCommand) Name() string { return "us-privacy:requests-overdue" }
func (OverdueCommand) Description() string {
	return "List consumer requests and appeals past their legal deadline"
}
func (OverdueCommand) Run(ctx context.Context, out *console.Console) error {
	requests, err := Overdue(ctx)
	if err != nil {
		return err
	}
	appeals, err := AppealOverdue(ctx)
	if err != nil {
		return err
	}
	if len(requests)+len(appeals) == 0 {
		out.Info("No overdue consumer requests or appeals.")
		return nil
	}
	for _, r := range requests {
		out.Linef("#%d %s due %s", r.ID, r.Type, r.DueAt.Format(time.DateTime))
	}
	for _, r := range appeals {
		out.Linef("#%d appeal due %s", r.ID, r.AppealDueAt.Format(time.DateTime))
	}
	out.Warnf("%d overdue consumer request(s), %d overdue appeal(s).", len(requests), len(appeals))
	return nil
}

// Migrations creates us_privacy_consumer_requests; Register adds it.
var Migrations = []db.Migration{{Name: "2026_12_07_990000_create_us_privacy_consumer_requests_table", Run: func(ctx context.Context) error {
	return schema.Create(ctx, "us_privacy_consumer_requests", func(t *schema.Blueprint) {
		t.ID()
		// String keys: subjects may use int, UUID or ULID keys. Null until the requester is identified.
		t.String("subject_type").Nullable()
		t.String("subject_id").Nullable()
		t.String("requester_name").Nullable()
		t.String("requester_email").Nullable()
		t.String("type").Length(30)
		t.String("status").Length(20).Index()
		// The consumer's state: its law sets the deadlines and the appeal.
		t.String("state").Length(2).Nullable()
		t.Text("details").Nullable()
		t.Text("response").Nullable()
		t.String("export_path").Nullable()
		t.Timestamp("due_at").Index()
		t.Timestamp("extended_at").Nullable()
		t.Text("extension_reason").Nullable()
		t.Timestamp("verified_at").Nullable()
		t.Timestamp("completed_at").Nullable()
		t.Timestamp("appealed_at").Nullable()
		t.Text("appeal_reason").Nullable()
		t.Timestamp("appeal_due_at").Nullable().Index()
		t.Timestamp("appeal_extended_at").Nullable()
		t.String("appeal_result").Length(10).Nullable()
		t.Text("appeal_response").Nullable()
		t.Timestamp("appeal_decided_at").Nullable()
		t.Timestamps()
		t.Index("subject_type", "subject_id")
	})
}}}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
