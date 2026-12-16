package authoring

import (
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// Route is the way a message of a Binding takes through the set: its ChatConnection, the Binding and its AgentBackend, each
// as the ID of an object of State.Objects (Object.ID), so that the page matches no name.
type Route struct {
	// Connection is the ID of the Binding's ChatConnection, Binding the Binding's own, and Backend the ID of its AgentBackend: the
	// objects its references name by the engine's reading, the Binding's namespace when a reference names none.
	Connection string `json:"connection"`
	Binding    string `json:"binding"`
	Backend    string `json:"backend"`
}

// The stops of a way, Way.End.
const (
	// StopConnection is the ChatConnection: it dropped the event.
	StopConnection = "connection"
	// StopBinding is the Binding: the connection handed the event on, and the Binding started no turn of it.
	StopBinding = "binding"
	// StopAgent is the agent: it would get the first turn. The preview calls nothing, the agent included.
	StopAgent = "agent"
)

// What the connection did with an event, ConnectionStop.Did.
const (
	// ConnectionRead is a webhook connection that decoded the event, read its fields and handed it on.
	ConnectionRead = "read"
	// ConnectionHandedOn is the Slack adapter, which handed the message on: one of a bot that a botMessage trigger of the Binding names.
	ConnectionHandedOn = "handed_on"
	// ConnectionDropped is a connection that dropped the event: no trigger of the Binding saw it.
	ConnectionDropped = "dropped"
)

// What the Binding did with an event, BindingStop.Did: the report's outcome, in its word, but for a bot's reply in a thread.
const (
	// BindingOtherChannel is an event of a channel other than the Binding's, which no trigger saw.
	BindingOtherChannel = string(samples.OutcomeOtherChannel)
	// BindingThreadReply is a bot's reply inside a thread, on which no trigger is tried.
	BindingThreadReply = tryout.ReasonThreadReply
	// BindingUnmatched and BindingExcluded are an event that the triggers of BindingStop.Triggers turned away, each at a rule:
	// excluded when an exclude turned it away after the match rules of its trigger held, at one trigger at least.
	BindingUnmatched = string(samples.OutcomeUnmatched)
	BindingExcluded  = string(samples.OutcomeExcluded)
	// BindingMatched is an event that the trigger of BindingStop.Triggers took, and whose first turn the agent would get.
	BindingMatched = string(samples.OutcomeMatched)
	// BindingClosed and BindingRefused are an event that the trigger of BindingStop.Triggers took, and of which no turn starts: a
	// message whose fields satisfy the trigger's thread.closeWhen, which closes its thread, or one whose first turn was refused.
	BindingClosed  = string(samples.OutcomeClosed)
	BindingRefused = string(samples.OutcomeRefused)
)

// Way is how far an event went along the route, and what each stop did with it, as the engine's report says: codes and numbers,
// for the page to put into words. The agent would get the first turn when the way ends at it, and is not called otherwise.
type Way struct {
	// End is the stop the event ended at: StopConnection, StopBinding or StopAgent.
	End        string         `json:"end"`
	Connection ConnectionStop `json:"connection"`
	// Binding is what the Binding did with the event. Null when End is StopConnection: no trigger of the Binding was tried on it.
	Binding *BindingStop `json:"binding"`
}

// ConnectionStop is what the connection did with an event.
type ConnectionStop struct {
	// Did is ConnectionRead, ConnectionHandedOn or ConnectionDropped.
	Did string `json:"did"`
	// Fields is, for ConnectionRead, how many fields the connection read from the event (every field it names, present or not);
	// 0 for any other Did.
	Fields int `json:"fields"`
	// Drop and Reason are, for ConnectionDropped, the report's outcome word, which names the drop, and the connection's reason code
	// for it. A webhook connection drops an event as malformed (reason schema, depth or duplicate_key), unmapped (no_channel, bad_id
	// or no_thread), ignored (no_actor) or self, the agent's own event, which has no reason. The Slack adapter drops a message, with
	// no reason, as ignored, one of a subtype it does not read or with nothing to read in it, or as other_bot, a bot's message that no
	// botMessage trigger of the Binding names the bot of. Both are empty for any other Did.
	Drop   string `json:"drop"`
	Reason string `json:"reason"`
}

// BindingStop is what the Binding did with an event.
type BindingStop struct {
	// Did is one of the Binding constants: BindingOtherChannel, BindingThreadReply, BindingUnmatched, BindingExcluded,
	// BindingMatched, BindingClosed or BindingRefused.
	Did string `json:"did"`
	// Triggers are indexes in the Binding's chat.triggers: the one trigger that took the event, for BindingMatched, BindingClosed
	// and BindingRefused; those that turned it away, in their order, for BindingUnmatched and BindingExcluded; [] for any other Did.
	Triggers []int `json:"triggers"`
}

// routeOf is the route of the Binding o, which the engine reads as info, from the one reading of the set that the check makes: nil when
// info is, when the engine finds no connection or no backend for it in the set, and when the set has no object of the ID of either,
// which is the case of one whose identity comes through a merge key.
func (c *check) routeOf(o *ObjectState, info *tryout.BindingInfo) *Route {
	if info == nil || info.Connection == "" || info.Backend == "" {
		return nil
	}
	r := &Route{Connection: kindChatConnection + "/" + info.Connection, Binding: o.ID, Backend: kindAgentBackend + "/" + info.Backend}
	if c.object(r.Connection) == nil || c.object(r.Backend) == nil {
		return nil
	}
	return r
}

// wayOf is the way of the event whose report is r, read from r alone: nil when there is no report, and for a report of the problems of
// a request that the engine did not run.
func wayOf(r *tryout.Report) *Way {
	if r == nil || r.Outcome == nil {
		return nil
	}
	conn, v := ConnectionStop{Did: ConnectionHandedOn}, r.Verdict
	switch d := r.Decode; {
	case d != nil && d.Outcome != decodeAccepted:
		return &Way{End: StopConnection, Connection: ConnectionStop{Did: ConnectionDropped, Drop: r.Outcome.Word, Reason: d.Reason}}
	case d != nil:
		conn = ConnectionStop{Did: ConnectionRead, Fields: len(d.Fields)}
	case v != nil && (v.Reason == tryout.ReasonDropped || r.Outcome.Word == string(samples.OutcomeOtherBot)):
		// The Slack adapter hands on no message of a bot that no botMessage trigger names (the Intake's AcceptsBot).
		return &Way{End: StopConnection, Connection: ConnectionStop{Did: ConnectionDropped, Drop: r.Outcome.Word}}
	}
	b := &BindingStop{Did: r.Outcome.Word, Triggers: []int{}}
	w := &Way{End: StopBinding, Connection: conn, Binding: b}
	switch {
	case v == nil: // the connection took the event, in another channel: other_channel
	case v.Reason == tryout.ReasonThreadReply:
		b.Did = BindingThreadReply
	case v.Trigger != nil:
		b.Triggers = []int{*v.Trigger}
		if r.TurnStarts() {
			w.End = StopAgent
		}
	default:
		for _, m := range v.Why {
			b.Triggers = append(b.Triggers, m.Trigger)
		}
	}
	return w
}

// decodeAccepted is the outcome of a webhook event that the connection takes (tryout.DecodeReport.Outcome).
const decodeAccepted = "accepted"
