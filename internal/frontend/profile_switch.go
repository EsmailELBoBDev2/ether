package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrProfilePINRequired     = errors.New("profile PIN required")
	ErrProfilePINIncorrect    = errors.New("incorrect profile PIN")
	ErrProfileRequestConflict = errors.New("profile switch request changed")
)

type Profile struct {
	ID          int64
	Name        string
	PINRequired bool
}

type ProfileSwitchRequest struct {
	Credential, Key, PIN string
	Device               Device
	TargetID             int64
	Body                 []byte
	ProjectViewer        func(*Viewer) ([]byte, error)
}

type ProfileSwitchResult struct {
	AccessToken  string          `json:"accessToken"`
	RefreshToken string          `json:"refreshToken"`
	ExpiresAt    time.Time       `json:"expiresAt"`
	Viewer       json.RawMessage `json:"viewer"`
	RetiredScope string          `json:"-"`
}

type ProfileSwitchIdentity interface {
	ProfileSwitchingAvailable() bool
	Profiles(context.Context, string, Device) (Profile, []Profile, error)
	SwitchProfile(context.Context, ProfileSwitchRequest) (ProfileSwitchResult, error)
}
