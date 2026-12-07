package startsettings

// These JSON types describe the injection API only. Skill URI selection and
// normalization belong to the separate skill selection contract.
type addInjectedSkillRequest struct {
	SkillURI     string `json:"skillUri"`
	SkillAs      string `json:"skillAs,omitempty"`
	Optional     bool   `json:"optional,omitempty"`
	AllowProgeny bool   `json:"allowProgeny,omitempty"` // User scope only.
	SortOrder    int    `json:"sortOrder,omitempty"`
}

type injectedSkillEntry struct {
	addInjectedSkillRequest
	ID        string `json:"id"`
	SkillName string `json:"skillName,omitempty"`
	SkillSlug string `json:"skillSlug,omitempty"`
}

type injectedSkillList struct {
	Entries []injectedSkillEntry `json:"entries"`
}

type hubInjectedSkillReference struct {
	URI      string `json:"uri"`
	As       string `json:"as,omitempty"`
	Optional bool   `json:"optional,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

type hubInjectedSkills struct {
	System      []hubInjectedSkillReference `json:"system"`
	UserDefined []hubInjectedSkillReference `json:"user_defined"`
}

// The hub write request never owns or sends the immutable system entries.
type setHubInjectedSkillsRequest struct {
	UserDefined []hubInjectedSkillReference `json:"user_defined"`
}
