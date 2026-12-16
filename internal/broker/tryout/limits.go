package tryout

import "github.com/agentkourier/agent-kourier/internal/broker"

// The engine's bounds on what it is given. Each is a constant: no setting changes it. Past one, the request is an InputError
// that names the bound. A caller that reads the input from somewhere (a file, a request) bounds its read by the same numbers.
const (
	// MaxBody is the largest body an input may carry, a webhook's or a Slack message's: the chat listener's cap on a request's
	// body (broker.MaxChatBody), so that try takes no body the listener would refuse with 413.
	MaxBody = broker.MaxChatBody
	// MaxCaseBytes is the largest message case.
	MaxCaseBytes = 2 << 20
	// MaxHeaders is the most headers a webhook input may carry, values counted one by one, and MaxHeaderValue the longest value.
	MaxHeaders     = 64
	MaxHeaderValue = 8 << 10
	// MaxConfigFiles and MaxConfigBytes bound the config files a request may carry, in number and in their total size. The broker's
	// own load has no such bound: these are the engine's, for a caller that hands it files it did not choose. Each file is also held
	// to the loader's cap on one file.
	MaxConfigFiles = 256
	MaxConfigBytes = 16 << 20
	// MaxKeptIndex is the largest index.yaml of a set's kept example events, which holds the headers of its webhook events. Each body
	// beside it is held to MaxBody, and each message case to MaxCaseBytes; samples.MaxKept bounds how many there are.
	MaxKeptIndex = 1 << 20
)
