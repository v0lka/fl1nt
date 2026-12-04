package skills

import "testing"

// TestParseFrontmatter_DelimiterStrictness pins the delimiter grammar shared by
// the skills and agents parsers (the two copies must stay in sync): the opening
// "---" must start the document (an optional UTF-8 BOM and at most one leading
// blank line are the only things that may precede it), and every delimiter must
// occupy a whole line, so "---junk" is rejected rather than silently
// accepted.
func TestParseFrontmatter_DelimiterStrictness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		wantErr  bool
		wantName string
		wantBody string
	}{
		{name: "LF", content: "---\nname: a\ndescription: d\n---\nBody", wantName: "a", wantBody: "Body"},
		{name: "CRLF", content: "---\r\nname: a\r\ndescription: d\r\n---\r\nBody", wantName: "a", wantBody: "Body"},
		{name: "opening delimiter with trailing junk rejected", content: "---junk\nname: a\n---\nBody", wantErr: true},
		{name: "closing delimiter with trailing junk rejected", content: "---\nname: a\n---junk\nBody", wantErr: true},
		{name: "text before opening delimiter rejected", content: "preface\n---\nname: a\n---\nBody", wantErr: true},
		{name: "UTF-8 BOM accepted", content: "\ufeff---\nname: a\ndescription: d\n---\nBody", wantName: "a", wantBody: "Body"},
		{name: "one leading blank line accepted", content: "\n---\nname: a\ndescription: d\n---\nBody", wantName: "a", wantBody: "Body"},
		{name: "one leading CRLF blank line accepted", content: "\r\n---\r\nname: a\r\ndescription: d\r\n---\r\nBody", wantName: "a", wantBody: "Body"},
		{name: "two leading blank lines rejected", content: "\n\n---\nname: a\ndescription: d\n---\nBody", wantErr: true},
		{name: "trailing spaces on the delimiters accepted", content: "--- \nname: a\ndescription: d\n---  \nBody", wantName: "a", wantBody: "Body"},
		{name: "trailing tab on the delimiters accepted", content: "---\t\nname: a\ndescription: d\n---\t\nBody", wantName: "a", wantBody: "Body"},
		{name: "valid document", content: "---\nname: valid\ndescription: d\n---\n\nBody text", wantName: "valid", wantBody: "Body text"},
		{name: "closing delimiter at EOF with empty body", content: "---\nname: a\n---", wantName: "a", wantBody: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			meta, body, err := parseFrontmatter(tt.content)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if meta.Name != tt.wantName {
				t.Errorf("name = %q, want %q", meta.Name, tt.wantName)
			}
			if body != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}
