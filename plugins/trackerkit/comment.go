package trackerkit

import "time"

// Comment is a stored task comment.
type Comment struct {
	ID        string    `yaml:"id" json:"id"`
	Author    string    `yaml:"author,omitempty" json:"author,omitempty"`
	IsBot     bool      `yaml:"is_bot,omitempty" json:"is_bot,omitempty"`
	Body      string    `yaml:"body" json:"body"`
	Slot      string    `yaml:"slot,omitempty" json:"slot,omitempty"`
	CreatedAt time.Time `yaml:"created_at" json:"created_at"`
	// Trusted means the factory, or someone who may change the task itself, wrote the comment. IsBot
	// does not say that: on a shared tracker anyone can post a factory marker.
	Trusted bool `yaml:"trusted,omitempty" json:"trusted,omitempty"`
	// Outsider means the tracker says that the author has no access to the project, so nothing may
	// happen because of the comment. It stays false on a tracker that cannot tell.
	Outsider bool `yaml:"outsider,omitempty" json:"outsider,omitempty"`
}
