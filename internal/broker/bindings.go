// Package broker composes Agent Kourier's parts into the running broker (WP-35). This file holds the
// Bindings the session manager resolves each Binding's backend through.
package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/dialect/generic"
	"github.com/agentkourier/agent-kourier/internal/dialect/kagentv1"
	"github.com/agentkourier/agent-kourier/internal/identity"
	"github.com/agentkourier/agent-kourier/internal/interact"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/session"
)

// Snapshots is where the current config comes from: *config.Reloader.
type Snapshots interface {
	// Current returns the latest good snapshot, or nil before the first load.
	Current() *config.Snapshot
}

// Options configures Bindings. OnRejected is required: NewBindings refuses Options without it, and names it. The rest
// are tunables with defaults.
type Options struct {
	// Agent applies to every agent the pools hand out.
	Agent agent.Config
	// ResponseTimeout is the kagent-v1 dialect's bound on a call's response headers; zero means
	// the dialect's default.
	ResponseTimeout time.Duration
	// OnRejected is called once for each credential a backend rejected, for a metric, with the
	// Binding's namespace/name. Turns run concurrently, so it may be called from several
	// goroutines at once and must be safe for that. Required.
	OnRejected func(binding string)
	// Platforms gives the platform that runs a connection, by "namespace/name", for its own acknowledgment reaction
	// (chat.Caps.AckReaction), which a Binding that names none gets: the reaction of the platform that runs the Binding's own
	// connection. A platform whose AckReaction is empty has no reactions, and a Binding on it shows none, even one it names. A
	// connection no platform runs (an error from Platforms, such as one wrapping chat.ErrConnectionDown) has no default to give,
	// and is not taken to have no reactions, so a reaction its Binding names is kept; nil Platforms gives no default at all. It also
	// says whether the platform carries a thread's root (session.Backend.RootContext), which a connection no platform runs does not.
	Platforms chat.Resolver[platformCaps]
	// fence, when set, refuses the calls that change what the agent holds (a send, an answer, a cancel) of a leader whose
	// lease is past its renew deadline (fenceAgent). Nil with SQLite, which has no lease. Set only by the leader half, which is
	// where the Bindings of a running broker are built.
	fence *leaseFence
}

// platformCaps is what Bindings asks of a chat platform: what it can do, for the acknowledgment reaction it has of its own.
type platformCaps interface {
	Capabilities() chat.Caps
}

// kit is what one dialect needs: the dialect itself, the pool that connects through it, its
// attribution, and how to close the idle connections of the transport its clients share.
type kit struct {
	dialect   dialect.Dialect
	pool      *agent.Pool
	attribute func(*a2a.Message, dialect.User)
	closeIdle func()
}

var (
	_ session.Bindings = (*Bindings)(nil)
	_ interact.Lookup  = (*Bindings)(nil)
)

// Bindings is a session.Bindings over the config's current snapshot. Every call looks the Binding
// up in the snapshot that is current then, so a reload takes effect on the next call, and builds
// the Binding's identity afresh. The credentials are read for each request the agent makes, never
// kept, so a token rotated in its Secret is sent from the next call on, even by a Backend a
// session already holds. It is safe for concurrent use.
type Bindings struct {
	snaps   Snapshots
	secrets identity.SecretReader
	aud     identity.Auditor
	opts    Options
	kits    map[v1alpha1.Dialect]kit // one pool per dialect; a2a and kagent-v1
}

// NewBindings returns Bindings that read the config from snaps, Secrets through secrets, and
// record rejected credentials through aud. It refuses a nil snaps, secrets or aud, and Options without OnRejected,
// naming what is missing. Close it when done.
func NewBindings(snaps Snapshots, secrets identity.SecretReader, aud identity.Auditor, opts Options) (*Bindings, error) {
	switch {
	case snaps == nil:
		return nil, errors.New("broker: snaps is required for Bindings: it is where the config comes from")
	case secrets == nil:
		return nil, errors.New("broker: secrets is required for Bindings: it is where the credentials come from")
	case aud == nil:
		return nil, errors.New("broker: aud is required for Bindings: a rejected credential is recorded")
	case opts.OnRejected == nil:
		return nil, errors.New("broker: Options.OnRejected is required for Bindings: a rejected credential is counted")
	}
	d := kagentv1.New(opts.ResponseTimeout)
	g := generic.New(opts.ResponseTimeout)
	return &Bindings{
		snaps: snaps, secrets: secrets, aud: aud, opts: opts,
		kits: map[v1alpha1.Dialect]kit{v1alpha1.DialectKagentV1: {d, agent.NewPool(d, opts.Agent), d.Attribute, d.CloseIdleConnections}, v1alpha1.DialectA2A: {g, agent.NewPool(g, opts.Agent), g.Attribute, g.CloseIdleConnections}},
	}, nil
}

// Close closes the agent pools, which cancel and wait for the CheckAgent calls in flight, then the idle connections
// of the dialects' transports, so that no idle connection's goroutine outlives it. Streams already running end with
// their own context. Calls after it fail.
func (b *Bindings) Close() {
	for _, k := range b.kits {
		k.pool.Close()
		k.closeIdle()
	}
}

// resolve finds the Binding named "namespace/name" in the current snapshot, and the kit of its
// backend's dialect. The errors are those of Backend.
func (b *Bindings) resolve(name string) (config.ResolvedBinding, kit, error) {
	rb, err := b.find(name)
	if err != nil {
		return config.ResolvedBinding{}, kit{}, err
	}
	k, ok := b.kits[rb.Backend.Spec.Dialect]
	if !ok {
		return config.ResolvedBinding{}, kit{}, fmt.Errorf("broker: Binding %s: backend %s uses the %q dialect, supported dialects are %q and %q",
			name, v1alpha1.NamespacedName(rb.Backend.Namespace, rb.Backend.Name), rb.Backend.Spec.Dialect, v1alpha1.DialectKagentV1, v1alpha1.DialectA2A)
	}
	return rb, k, nil
}

// find finds the Binding named "namespace/name" in the current snapshot. An error wrapping session.ErrUnknownBinding means the config
// has no such Binding; any other, that no config has loaded yet.
func (b *Bindings) find(name string) (config.ResolvedBinding, error) {
	snap := b.snaps.Current()
	if snap == nil {
		return config.ResolvedBinding{}, fmt.Errorf("broker: Binding %s: the config has not loaded yet", name)
	}
	ns, n, ok := strings.Cut(name, "/")
	rb, found := snap.Binding(ns, n)
	if !ok || !found {
		return config.ResolvedBinding{}, fmt.Errorf("%w: %s", session.ErrUnknownBinding, name)
	}
	return rb, nil
}

// FeedbackEnabled is the feedback.enabled of the Binding named "namespace/name", from the snapshot that is current: whether its
// answers to people carry the feedback buttons, so whether a vote on one is taken (feedback.Bindings). Its errors are those of find.
func (b *Bindings) FeedbackEnabled(name string) (bool, error) {
	rb, err := b.find(name)
	if err != nil {
		return false, err
	}
	return rb.Binding.Spec.Feedback.Enabled, nil
}

// Backend returns the backend of the Binding named "namespace/name". An error wrapping
// session.ErrUnknownBinding means the config has no such Binding. Any other error means the
// Binding cannot be served now: no config has loaded yet, or its backend speaks a dialect
// Agent Kourier has not built.
func (b *Bindings) Backend(name string) (session.Backend, error) {
	rb, k, err := b.resolve(name)
	if err != nil {
		return session.Backend{}, err
	}
	src, err := identity.New(rb.Binding, rb.Backend, b.secrets, b.aud, identity.Options{OnRejected: b.opts.OnRejected})
	if err != nil {
		return session.Backend{}, fmt.Errorf("broker: Binding %s: %w", name, err)
	}
	ackEnabled, ackEmoji := acknowledgment(rb.Binding.Spec.Chat.Acknowledgment, b.reactionsOf(rb.Connection))
	var ag session.AgentAPI = k.pool.Agent(src.Target())
	if b.opts.fence != nil {
		ag = fenceAgent(ag, b.opts.fence)
	}
	return session.Backend{
		Name: v1alpha1.NamespacedName(rb.Backend.Namespace, rb.Backend.Name), AgentName: v1alpha1.NamespacedName(rb.Binding.Spec.Agent.Namespace, rb.Binding.Spec.Agent.Name), Dialect: string(rb.Backend.Spec.Dialect),
		ThreadTTL:                rb.Binding.Spec.Session.ThreadTTL.Duration,
		Agent:                    ag,
		Attribute:                k.attribute,
		ParseInteraction:         k.dialect.ParseInteraction,
		Platform:                 actorPlatform(rb.Connection.Spec),
		Rejected:                 src.Rejected,
		Identity:                 src.Identity(),
		Output:                   rb.Binding.Spec.Chat.Output,
		Progress:                 rb.Binding.Spec.Chat.Progress,
		Feedback:                 rb.Binding.Spec.Feedback.Enabled,
		ThreadReplies:            rb.Binding.Spec.Chat.ThreadReplies,
		RootContext:              rootContextOf(b.opts.Platforms, v1alpha1.NamespacedName(rb.Connection.Namespace, rb.Connection.Name)),
		Mentions:                 rb.Binding.Spec.Chat.Mentions,
		MaxMentions:              rb.Binding.Spec.Chat.MentionCap(),
		MentionPrompt:            render.MentionPrompt(rb.Binding.Spec.Chat.Mentions, rb.Binding.Spec.Chat.MentionCap()),
		AcknowledgmentEnabled:    ackEnabled,
		AcknowledgmentEmoji:      ackEmoji,
		AcknowledgmentConfigured: true,
	}, nil
}

// CheckAgent reports whether the agent of the Binding named "namespace/name" can be reached now, for the
// verification of Bindings: it fetches the agent card on a fresh connection, through the pool and the
// identity a call of the Binding uses (agent.Pool.Check), and sends the agent nothing. The Binding is resolved as
// Backend resolves it, so an error wrapping session.ErrUnknownBinding means the config has no such Binding.
//
// The error is the probe's as it is, never typed by what a status means to a call: a 403 is a
// *dialect.HTTPStatusError and not agent.ErrCredentialsRejected, and the caller finds the cause with
// errors.As and errors.Is (see agent.Pool.Check). It never calls identity.Source.Rejected, so a token the backend
// rejects, probed on a schedule, writes no audit row and does not count as a rejected credential. It is not
// fenced (fenceAgent): the card fetch changes nothing the agent holds.
func (b *Bindings) CheckAgent(ctx context.Context, name string) error {
	_, err := b.AgentCard(ctx, name)
	return err
}

// AgentCard is CheckAgent, and also returns the card it fetched (agent.Pool.CheckCard), for agent-kourier try, which shows the
// card's name. On an error it returns no card, and the error is CheckAgent's.
func (b *Bindings) AgentCard(ctx context.Context, name string) (*a2a.AgentCard, error) {
	rb, k, err := b.resolve(name)
	if err != nil {
		return nil, err
	}
	src, err := identity.New(rb.Binding, rb.Backend, b.secrets, b.aud, identity.Options{})
	if err != nil {
		return nil, fmt.Errorf("broker: Binding %s: %w", name, err)
	}
	return k.pool.CheckCard(ctx, src.Target())
}

// platformReactions is what Bindings knows of the reactions of the platform that runs a connection.
type platformReactions struct {
	// own is the platform's own acknowledgment reaction (chat.Caps.AckReaction), empty when it has none or no platform is known.
	own string
	// none says that the platform runs and has no reactions at all (its AckReaction is empty). A connection that no platform runs
	// now is not known to have none.
	none bool
}

// reactionsOf is what the platform that runs conn, the ChatConnection of a Binding, has of reactions: nothing is known when none
// runs it or Bindings was given no platforms.
func (b *Bindings) reactionsOf(conn *v1alpha1.ChatConnection) platformReactions {
	return reactionsOf(b.opts.Platforms, v1alpha1.NamespacedName(conn.Namespace, conn.Name))
}

// reactionsOf is what the platform that platforms gives for conn ("namespace/name") has of reactions: nothing is known when platforms
// is nil or has no platform for conn.
func reactionsOf(platforms chat.Resolver[platformCaps], conn string) platformReactions {
	if platforms == nil {
		return platformReactions{}
	}
	p, err := platforms.Platform(conn)
	if err != nil {
		return platformReactions{}
	}
	own := p.Capabilities().AckReaction
	return platformReactions{own: own, none: own == ""}
}

// rootContextOf says whether the platform that platforms gives for conn ("namespace/name") carries a thread's root
// (chat.Caps.RootContext, D56). A connection that no platform runs now, or nil platforms, gives false: its first turns ask for nothing.
func rootContextOf(platforms chat.Resolver[platformCaps], conn string) bool {
	if platforms == nil {
		return false
	}
	p, err := platforms.Platform(conn)
	return err == nil && p.Capabilities().RootContext
}

// ackUnshown reports whether the acknowledgment ack names a reaction that no message shows: it names one (namesReaction), and the
// platform is known to have no reactions. Such a Binding has an AcknowledgmentShown condition, False.
func ackUnshown(ack *v1alpha1.ChatAcknowledgment, platform platformReactions) bool {
	return platform.none && namesReaction(ack)
}

// namesReaction reports whether the acknowledgment ack is enabled and names a reaction: the half of ackUnshown that the spec says.
func namesReaction(ack *v1alpha1.ChatAcknowledgment) bool {
	return ack != nil && ack.Emoji != "" && (ack.Enabled == nil || *ack.Enabled)
}

// acknowledgment is whether a Binding reacts to an accepted message, and with which reaction: the one the Binding names, else the
// platform's own (chat.Caps.AckReaction). The API fills in neither, so an acknowledgment that is not written is enabled, and with no
// platform default known it shows nothing until a Binding names a reaction. A platform that has no reactions shows none, whatever the
// Binding names: each would be refused, and the Binding's AcknowledgmentShown condition says so instead (ackUnshown).
func acknowledgment(ack *v1alpha1.ChatAcknowledgment, platform platformReactions) (enabled bool, reaction string) {
	enabled, reaction = true, platform.own
	if ack != nil {
		if ack.Enabled != nil {
			enabled = *ack.Enabled
		}
		if ack.Emoji != "" && !platform.none {
			reaction = ack.Emoji
		}
	}
	return enabled, reaction
}

// CancelTask asks the agent of the Binding named "namespace/name" to cancel the task, for the retention of a task that a
// crash left on a session that expired long ago, and returns the Binding's service identity, which the call was made under
// (it is empty when the Binding could not be resolved, and nothing was called). An error wrapping session.ErrUnknownBinding
// means the config has no such Binding; any other is the agent's, or a Binding that cannot be served now.
func (b *Bindings) CancelTask(ctx context.Context, binding, taskID string) (string, error) {
	be, err := b.Backend(binding)
	if err != nil {
		return "", err
	}
	if _, err := be.Agent.CancelTask(ctx, a2a.TaskID(taskID)); err != nil {
		return be.Identity, fmt.Errorf("cancel task: %w", err)
	}
	return be.Identity, nil
}

// reporter is what a Snapshots that knows what its source refused adds: *config.Reloader.
type reporter interface{ Report() config.Report }

// ThreadTTLs returns the threadTTL of every Binding of the current snapshot, by "namespace/name", and false before the
// first load, when nothing is known: it is what the retention of sessions measures a session's expiry by.
func (b *Bindings) ThreadTTLs() (map[string]time.Duration, bool) {
	ttls, _, ok := b.ThreadTTLsAndUnserved()
	return ttls, ok
}

// ThreadTTLsAndUnserved returns what ThreadTTLs does, and with it the "namespace/name" of each Binding that exists in the
// cluster and is not in the snapshot: one that is not valid and has no good generation to serve, or whose references fail,
// or that lost its channel. The retention skips the sessions of such a Binding, which are not those of one that was deleted
// (retention.Config.ThreadTTLsAndUnserved). Both come from one snapshot: read apart, a reload between the reads that serves
// a Binding would leave it in neither, and its sessions would be held to the shorter reckoning of an unknown Binding. Only a
// source that fails one object at a time knows any unserved Binding; the files' Reloader has none, and a Snapshots that
// cannot report none either.
func (b *Bindings) ThreadTTLsAndUnserved() (ttls map[string]time.Duration, unserved []string, ok bool) {
	var snap *config.Snapshot
	if r, isReporter := b.snaps.(reporter); isReporter {
		rep := r.Report()
		snap, unserved = rep.Snapshot, rep.Unserved()
	} else {
		snap = b.snaps.Current()
	}
	if snap == nil {
		return nil, nil, false
	}
	ttls = map[string]time.Duration{}
	for _, rb := range snap.Bindings() {
		ttls[v1alpha1.NamespacedName(rb.Binding.Namespace, rb.Binding.Name)] = cmp.Or(rb.Binding.Spec.Session.ThreadTTL.Duration, v1alpha1.DefaultThreadTTL)
	}
	return ttls, unserved, true
}

// Binding returns what the interactions need of the Binding named "namespace/name", from the
// snapshot that is current: the dialect that reads and answers its pauses, the identity its audit
// rows name, which pauses it allows, and how long one waits. Its errors are those of Backend: one
// wrapping session.ErrUnknownBinding means the config has no such Binding.
func (b *Bindings) Binding(name string) (interact.Binding, error) {
	rb, k, err := b.resolve(name)
	if err != nil {
		return interact.Binding{}, err
	}
	src, err := identity.New(rb.Binding, rb.Backend, b.secrets, b.aud, identity.Options{})
	if err != nil {
		return interact.Binding{}, fmt.Errorf("broker: Binding %s: %w", name, err)
	}
	in := rb.Binding.Spec.Interactions
	return interact.Binding{
		Dialect: k.dialect, Identity: src.Identity(), Platform: actorPlatform(rb.Connection.Spec), AskUser: in.AskUser, ToolApprovals: in.ToolApprovals,
		ApproverGroups: slices.Clone(in.ApproverGroups), Timeout: in.Timeout.Duration,
		Mentions: slices.Clone(rb.Binding.Spec.Chat.Mentions), MaxMentions: rb.Binding.Spec.Chat.MentionCap(),
	}, nil
}
