package core

import (
	"encoding/json"
	"time"
)

// CommandType names the kind of a command and decides how its payload is decoded.
type CommandType string

// Command types.
const (
	// CommandStartWorker starts a worker on an issue. Its payload is StartWorker.
	CommandStartWorker CommandType = "start_worker"
	// CommandFindWorker looks for the session of a worker whose start was cut short. Its payload is FindWorker.
	CommandFindWorker CommandType = "find_worker"
	// CommandCheckPullRequest reads the state of a finished worker's pull request, or the head of one that is merged. Its
	// payload is CheckPullRequest.
	CommandCheckPullRequest CommandType = "check_pull_request"
	// CommandMergePullRequest merges a finished worker's pull request that passed the merge gate. Its payload is
	// MergePullRequest.
	CommandMergePullRequest CommandType = "merge_pull_request"
	// CommandDeleteBranch deletes the branch of a pull request that muster merged. Its payload is DeleteBranch.
	CommandDeleteBranch CommandType = "delete_branch"
	// CommandKeepNotes copies a finished worker's notes to where they outlive the worker. Its payload is KeepNotes.
	CommandKeepNotes CommandType = "keep_notes"
	// CommandRemoveWorker removes a finished worker's session and worktree. Its payload is RemoveWorker.
	CommandRemoveWorker CommandType = "remove_worker"
	// CommandSendMessage sends the user's answer to a worker that asked a question. Its payload is SendMessage.
	CommandSendMessage CommandType = "send_message"
	// CommandSendFix sends a pull request that failed the merge gate back to its worker. Its payload is SendFix.
	CommandSendFix CommandType = "send_fix"
	// CommandGiveUp gives up on a pull request that was sent back MaxFixes times or was closed. Its payload is GaveUp.
	CommandGiveUp CommandType = "give_up"
	// CommandWaitForWork makes the run wait for new issues before it ends. Its payload is WaitForWork.
	CommandWaitForWork CommandType = "wait_for_work"
	// CommandRunTriage has a session judge the issues that wait for triage. Its payload is RunTriage.
	CommandRunTriage CommandType = "run_triage"
	// CommandApplyVerdict applies the verdict of a triage to its issue. Its payload is ApplyVerdict.
	CommandApplyVerdict CommandType = "apply_verdict"
	// CommandFinishRun ends the run. Its payload is FinishRun.
	CommandFinishRun CommandType = "finish_run"
)

// Command is an action Reduce asks the executor to perform through a port.
type Command struct {
	// ID identifies the command. It is derived from the state that produced it, so the same log always
	// yields the same IDs and a command can be recognized after a crash.
	ID string `json:"id"`
	// Type names the kind of command.
	Type CommandType `json:"type"`
	// Payload holds the command's data as JSON; its shape depends on Type.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// StartWorker is the payload of CommandStartWorker.
type StartWorker struct {
	// Rounds is the number of review rounds, or nil when the worker chooses.
	Rounds *int `json:"rounds,omitempty"`
	// Repo is the repository as "owner/repo".
	Repo string `json:"repo"`
	// Name is the name of the worker's session.
	Name string `json:"name"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// PermissionMode is the permission mode of the worker.
	PermissionMode string `json:"permission_mode"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// FindWorker is the payload of CommandFindWorker.
type FindWorker struct {
	// RequestedAt is when the start was asked for.
	RequestedAt time.Time `json:"requested_at"`
	// Name is the name of the worker's session.
	Name string `json:"name"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// CheckPullRequest is the payload of CommandCheckPullRequest.
type CheckPullRequest struct {
	// Repo is the repository as "owner/repo". A pull request of another one is not the worker's.
	Repo string `json:"repo"`
	// URL is the pull request, as the worker reported it.
	URL string `json:"url"`
	// Issue is the issue number.
	Issue int `json:"issue"`
	// Merged is true when the pull request is known to be merged and only the commit at its head is to be read, for the
	// removal of the worker.
	Merged bool `json:"merged,omitempty"`
}

// MergePullRequest is the payload of CommandMergePullRequest.
type MergePullRequest struct {
	// Repo is the repository as "owner/repo". A pull request of another one is not the worker's.
	Repo string `json:"repo"`
	// URL is the pull request, as the worker reported it.
	URL string `json:"url"`
	// Head is the commit that passed. Nothing is merged when the pull request has another one by now.
	Head string `json:"head"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// DeleteBranch is the payload of CommandDeleteBranch.
type DeleteBranch struct {
	// Repo is the repository as "owner/repo". A pull request of another one is not the worker's.
	Repo string `json:"repo"`
	// URL is the merged pull request, as the worker reported it.
	URL string `json:"url"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// KeepNotes is the payload of CommandKeepNotes.
type KeepNotes struct {
	// RequestedAt is when the worker was asked for. Notes kept before are not the worker's.
	RequestedAt time.Time `json:"requested_at"`
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// RemoveWorker is the payload of CommandRemoveWorker.
type RemoveWorker struct {
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// MergedHead is the head commit of the worker's merged pull request, empty when it is not known. The commits it
	// holds are merged and need not be on a remote.
	MergedHead string `json:"merged_head,omitempty"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// SendMessage is the payload of CommandSendMessage.
type SendMessage struct {
	// AskedAt is when the worker asked, zero when unknown. A worker that wrote something since is sent nothing.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// ID is the short id of the worker's session.
	ID string `json:"id"`
	// Worktree is the name of the worker's git worktree, not its path.
	Worktree string `json:"worktree"`
	// Text is the user's answer.
	Text string `json:"text"`
	// Issue is the issue number.
	Issue int `json:"issue"`
}

// FinishRun is the payload of CommandFinishRun.
type FinishRun struct {
	// Reason says why the run ends.
	Reason string `json:"reason"`
}
