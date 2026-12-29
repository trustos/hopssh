package portmap

import (
	"errors"
	"strings"
	"unicode"
)

// why is the reason that a probe gave no outside port. The higher one says
// more: a router that answered explains it better than one that was silent.
type why int

const (
	whySilent       why = iota // nobody answered
	whyNoGateway               // and there is no router to ask
	whyAnswered                // an answer that is none of the ones below
	whyNotAllowed              // the router opens ports for nobody, or not for us
	whyAllRefused              // each port that we asked for is refused
	whySamePort                // it opens only the inside port's number, which is taken
	whyNoPublicAddr            // an open port would lead nowhere
)

// String is what the user reads, in the log and in `hop-agent status`. These
// are fixed texts: nothing that a router wrote, and no number that changes
// from one probe to the next.
func (w why) String() string {
	switch w {
	case whyNoGateway:
		return "no router found"
	case whyAnswered:
		return "the router answered, but opened no port"
	case whyNotAllowed:
		return "the router does not allow devices to open ports"
	case whyAllRefused:
		return "the router refused every port asked for"
	case whySamePort:
		return "the router opens only the port this device uses inside, and that one is taken"
	case whyNoPublicAddr:
		return "the router has no public address of its own"
	default:
		return "no router here opens ports"
	}
}

// whyError is an error whose reason is known. Its text stays as it is.
type whyError struct {
	error
	why why
}

func (e *whyError) Unwrap() error { return e.error }

func because(w why, err error) error { return &whyError{err, w} }

// answered marks an error that came after the router had answered.
func answered(err error) error {
	if whyOf(err) < whyAnswered {
		return because(whyAnswered, err)
	}
	return err
}

func whyOf(err error) why {
	var known *whyError
	var fault *soapErr
	switch {
	case errors.As(err, &known):
		return known.why
	case errors.Is(err, errPortRefused):
		return whyAllRefused
	case errors.As(err, &fault):
		if fault.Code == upnpErrNotAuthorized {
			return whyNotAllowed
		}
		return whyAnswered
	}
	return whySilent
}

// maxText bounds a text that a router may have written, in characters.
const maxText = 200

// CleanText makes a text that comes from the network fit to log or print: on
// one line, without characters that a terminal obeys or that hide others, and
// not longer than maxText characters.
func CleanText(s string) string {
	if len(s) > 8*maxText { // a router's answer can be 1 MB
		s = s[:8*maxText]
	}
	s = strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxText {
		s = string(r[:maxText]) + "…"
	}
	return s
}
