package saves

// RunContainer is one container of a run's answer.
type RunContainer struct {
	Name     string `json:"name"`
	Revision string `json:"revision"` // 16 hex digits
	Deleted  bool   `json:"deleted"`
	Marker   string `json:"marker,omitempty"` // base64 of the commit file (absent for a deleted container)
}

// RunAnswer is what POST /<title>/v1/saves/runs returns.
type RunAnswer struct {
	Run        int64          `json:"run"`
	XUID       string         `json:"xuid"` // 0x + 16 hex digits
	GamerTag   string         `json:"gamertag"`
	Containers []RunContainer `json:"containers"`
}
