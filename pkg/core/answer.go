package core

import (
	"fmt"
	"strconv"
	"time"
)

// Answer is the user's answer to a question of a worker.
type Answer struct {
	// AskedAt is Worker.AskedAt of the question, zero when unknown.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// GivenAt is when the answer was recorded.
	GivenAt time.Time `json:"given_at"`
	// DeliveredAt is when the answer had surely reached the worker, zero before or when it did not.
	DeliveredAt time.Time `json:"delivered_at,omitzero"`
	// Ask is the question.
	Ask string `json:"ask,omitempty"`
	// Text is the answer.
	Text string `json:"text"`
	// Failure says why the answer was not delivered, empty when it was or when that is not known yet.
	Failure string `json:"failure,omitempty"`
}

// Undelivered reports whether a is an answer that is not known to have reached the worker. A nil Answer is none.
func (a *Answer) Undelivered() bool { return a != nil && a.DeliveredAt.IsZero() }

// AnswerRequest is an answer the user gives with "muster answer".
type AnswerRequest struct {
	// ID tells the request from others, so that its outcome can be found in the log.
	ID string `json:"id"`
	// Text is the answer.
	Text string `json:"text"`
	// Item is the ID of the attention item with the question the user saw, or 0 when there was none.
	Item uint64 `json:"item"`
	// Issue is the number of the worker's issue.
	Issue int `json:"issue"`
}

// AnswerGiven is the payload of EventAnswerGiven.
type AnswerGiven struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Text is the answer.
	Text string `json:"text"`
	// Request is the ID of the AnswerRequest.
	Request string `json:"request,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// AnswerDelivered is the payload of EventAnswerDelivered.
type AnswerDelivered struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// AnswerFailed is the payload of EventAnswerFailed.
type AnswerFailed struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Reason is the runtime's message.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// NotSent says that nothing was sent at all, so that the question can be answered again.
	NotSent bool `json:"not_sent,omitempty"`
}

// AnswerRefused is the payload of EventAnswerRefused.
type AnswerRefused struct {
	// Request is the ID of the AnswerRequest.
	Request string `json:"request"`
	// Reason says why the answer was not taken and what to do instead.
	Reason string `json:"reason"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// AnswerRefusedError is returned by CheckAnswer for an answer that must not be given.
type AnswerRefusedError struct {
	// Reason says why, and what the user can do instead.
	Reason string
}

// NewAnswerRefusedError returns an *AnswerRefusedError with reason.
func NewAnswerRefusedError(reason string) *AnswerRefusedError {
	return &AnswerRefusedError{Reason: reason}
}

// Error returns the reason.
func (e *AnswerRefusedError) Error() string { return e.Reason }

// CheckAnswer returns an *AnswerRefusedError unless r may be given to the worker of its issue: the worker must wait for
// an answer to a question in plain text, to which none was given yet, and it must be the question the user saw.
// A permission prompt and a dialog are never answered by muster. The refusals name the commands of hints.
func CheckAnswer(s *State, r *AnswerRequest, hints Hints) error {
	w, ok := s.Workers[r.Issue]
	ref := "#" + strconv.Itoa(r.Issue)

	switch {
	case !ok:
		return NewAnswerRefusedError(ref + " has no worker in this run")
	case !w.Active():
		return NewAnswerRefusedError("the worker of " + ref + " has reached its end, it waits for no answer")
	case w.Phase == PhaseBlocked && w.BlockedOn == BlockedOnPermission:
		return NewAnswerRefusedError(fmt.Sprintf("%s waits for a permission, which muster never gives: %s", ref, hints.Attach(w.ID, w.Worktree)))
	case w.Phase == PhaseBlocked && w.BlockedOn == BlockedOnDialog:
		return NewAnswerRefusedError(fmt.Sprintf("%s waits in a dialog, which a message cannot answer: %s", ref, hints.Attach(w.ID, w.Worktree)))
	case w.Phase != PhaseBlocked:
		return NewAnswerRefusedError(fmt.Sprintf("%s asks no question now, its worker is %s", ref, w.Phase))
	case w.answered() && w.Answer.Undelivered():
		return NewAnswerRefusedError(fmt.Sprintf("this question of %s was answered at %s, but the answer may not have reached the worker "+
			"(%s gives the worker up): %s and paste it: %s",
			ref, w.Answer.GivenAt.UTC().Format(time.RFC3339), hints.Remove(w.ID, w.Worktree), hints.Attach(w.ID, w.Worktree), w.Answer.Text))
	case w.answered():
		return NewAnswerRefusedError(fmt.Sprintf("this question of %s was answered already, at %s. To add something: %s",
			ref, w.Answer.GivenAt.UTC().Format(time.RFC3339), hints.Attach(w.ID, w.Worktree)))
	}

	if item, ok := OpenQuestion(s, r.Issue); !ok || item.ID != r.Item {
		return NewAnswerRefusedError(fmt.Sprintf("the answer was not sent, as %s asks something you may not have seen: %s\n"+
			"Run muster answer again to answer that", ref, w.Ask))
	}

	return nil
}

// Sending reports whether a is an answer whose sending has not come to an end yet. A nil Answer is none.
func (a *Answer) Sending() bool { return a.Undelivered() && a.Failure == "" }

// OpenQuestion returns the open attention item with the question of the worker of issue, if there is one.
func OpenQuestion(s *State, issue int) (Attention, bool) {
	for i := range s.Attention {
		if s.Attention[i].Kind == AttentionQuestion && s.Attention[i].Issue == issue {
			return s.Attention[i], true
		}
	}

	return Attention{}, false
}

// answered reports whether w waits for an answer to a question that the user answered already.
func (w *Worker) answered() bool {
	return w.Phase == PhaseBlocked && w.BlockedOn == BlockedOnQuestion && w.Answer != nil &&
		w.Answer.AskedAt.Equal(w.AskedAt) && w.Answer.Ask == w.Ask
}

// applyAnswerGiven records the answer to a question that has none yet. It does not need an active run: a worker can be
// answered while nobody runs muster.
func applyAnswerGiven(s *State, e *Event) error {
	var p AnswerGiven
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := activeWorker(s, e, p.Issue, p.ID)
	if err != nil {
		return err
	}

	if w.Phase != PhaseBlocked || w.BlockedOn != BlockedOnQuestion {
		return invalidEvent(e, fmt.Sprintf("the worker of issue #%d asks no question", p.Issue))
	}

	if w.answered() {
		return invalidEvent(e, fmt.Sprintf("the question of issue #%d has an answer", p.Issue))
	}

	if p.Text == "" {
		return invalidEvent(e, "empty answer")
	}

	w.Answer = &Answer{AskedAt: w.AskedAt, GivenAt: e.Time, Ask: w.Ask, Text: p.Text}
	w.NotSent = ""
	s.setWorker(&w)

	return nil
}

// applyAnswerSettled records whether an answer reached its worker. One that was not sent at all is dropped, so that the
// question is open again.
func applyAnswerSettled(s *State, e *Event) error {
	// An answer_delivered event has no reason.
	var p AnswerFailed
	if err := decodePayload(e, &p); err != nil {
		return err
	}

	w, err := activeWorker(s, e, p.Issue, p.ID)
	if err != nil {
		return err
	}

	if !w.Answer.Sending() {
		return invalidEvent(e, fmt.Sprintf("no answer is on its way to the worker of issue #%d", p.Issue))
	}

	answer := *w.Answer

	switch {
	case e.Type == EventAnswerDelivered:
		answer.DeliveredAt = e.Time
	case p.Reason == "":
		return invalidEvent(e, "no reason")
	case p.NotSent:
		w.Answer, w.NotSent = nil, p.Reason
		s.setWorker(&w)

		return nil
	default:
		answer.Failure = p.Reason
	}

	w.Answer = &answer
	s.setWorker(&w)

	return nil
}

// sendAnswer returns the command that sends the answer recorded by e to its worker. It is asked for only once: after a
// crash nobody knows whether the answer arrived, and the user is told to look.
func sendAnswer(s *State, e *Event) ([]Command, error) {
	var p AnswerGiven
	if err := decodePayload(e, &p); err != nil {
		return nil, err
	}

	w := s.Workers[p.Issue]

	cmd, err := newCommand(fmt.Sprintf("send_message/%d/%d", p.Issue, e.Seq), CommandSendMessage, SendMessage{
		Issue: p.Issue, ID: w.ID, Worktree: w.Worktree, AskedAt: w.AskedAt, Text: p.Text,
	})
	if err != nil {
		return nil, err
	}

	return []Command{cmd}, nil
}
