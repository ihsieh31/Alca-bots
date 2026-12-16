// Package host 將作業系統能力包成介面，讓領域層與平台無關。
package host

import (
	"context"
	"encoding/json"

	"github.com/ihsieh31/alca-bots/server/pkg/protocol"
)

type UnixUser struct {
	Name string `json:"name"`
	Home string `json:"home"`
	UID  uint32 `json:"uid"`
}

type ACL struct {
	Entries []string `json:"entries"`
}

type Accounts interface {
	CreateUser(context.Context, string) (UnixUser, error)
	DisableUser(context.Context, string) error
	DeleteUser(context.Context, string) error
	SetACL(context.Context, string, ACL) error
	EnsureWorker(context.Context, string) error
	StopWorker(context.Context, string) error
}

type WorkerIdentity struct {
	UserID string `json:"user_id,omitempty"`
	Name   string `json:"name"`
	Home   string `json:"home"`
	UID    uint32 `json:"uid"`
}

type SpawnSpec struct {
	ManifestSHA256   string          `json:"manifest_sha256"`
	Member           WorkerIdentity  `json:"member"`
	RunID            string          `json:"run_id"`
	AttemptID        string          `json:"attempt_id"`
	InputSnapshotID  string          `json:"input_snapshot_id"`
	WorkspaceVersion string          `json:"workspace_version"`
	Bundle           protocol.Bundle `json:"bundle"`
	ResumeRef        string          `json:"resume_ref,omitempty"`
	Model            string          `json:"model"`
	Token            []byte          `json:"token,omitempty"`
}

type Process interface {
	Output() <-chan json.RawMessage
	Cancel(context.Context) error
	Wait(context.Context) error
}

type Spawner interface {
	Spawn(context.Context, SpawnSpec) (Process, error)
}

type Workers interface {
	Spawner
	Status(context.Context, WorkerIdentity) (WorkerStatus, error)
	StopAttempt(context.Context, WorkerIdentity, string, string) error
}

type WorkerStatus struct {
	UserID           string   `json:"user_id,omitempty"`
	Version          string   `json:"version"`
	ActiveAttemptIDs []string `json:"active_attempt_ids"`
}

type LoginFlow interface {
	URL(context.Context) (string, error)
	Complete(context.Context, string) ([]byte, error)
	Close() error
}

type Logins interface {
	StartLogin(context.Context, WorkerIdentity, string) (LoginFlow, error)
}

type FS interface {
	Clone(context.Context, string, string) error
}

type Peer struct {
	UID    uint32
	GID    uint32
	Groups []uint32
}
