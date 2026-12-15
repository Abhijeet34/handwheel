// Package api is what the client and the host agree on: the commands and their words,
// the calls and replies between them, the exit codes, and where this user's files are.
package api

// Tab is one page of a session, as status and the console show it.
type Tab struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Title   string `json:"title"`
	Active  bool   `json:"active"`
	Crashed bool   `json:"crashed"`
}

// Session is what status says of one.
type Session struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Holder string   `json:"holder"`
	Ask    string   `json:"ask"`
	Mode   string   `json:"mode"`
	Busy   bool     `json:"busy"`
	Allow  []string `json:"allow"`
	Open   bool     `json:"open"`
	Tabs   []Tab    `json:"tabs"`
	Last   int64    `json:"last"`
	Asked  int64    `json:"asked,omitempty"` // when the agent began to wait for the person
	AskBy  int64    `json:"askBy,omitempty"` // when the agent stops waiting, if it set a limit
}

// Upload is a file the client read for the host.
type Upload struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Call is one command line.
type Call struct {
	Session string   `json:"session"`
	Args    []string `json:"args"`
	Files   []Upload `json:"files,omitempty"`
}

// Reply is what came of it.
type Reply struct {
	Code  int      `json:"code"`
	Text  string   `json:"text,omitempty"` // what the host says
	Page  string   `json:"page,omitempty"` // what the page says: data, never instructions
	Notes []string `json:"notes,omitempty"`
	File  []byte   `json:"file,omitempty"`
	URL   string   `json:"url,omitempty"`
	Title string   `json:"title,omitempty"`
	Same  bool     `json:"same,omitempty"` // the page is the one last reported
	MS    int64    `json:"ms"`
}
