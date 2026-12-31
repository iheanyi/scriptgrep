package crawler

import (
	"strings"
	"testing"
)

func TestParseIndexDOM(t *testing.T) {
	sample := `<html><body>
		<p><a href="/Movie Scripts/10 Things I Hate About You Script.html">10 Things I Hate About You</a> (1997-11 Draft)<br><i>Written by Karen McCullah Lutz,Kirsten Smith</i><br></p>
		<p><a href="/Movie Scripts/1492: Conquest of Paradise Script.html">1492: Conquest of Paradise</a> (Undated Draft)<br><i>Written by Roslyne Bosch</i></p>
	</body></html>`

	entries := ParseIndex(sample)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Title != "10 Things I Hate About You" || entries[0].DraftInfo != "1997-11 Draft" {
		t.Fatalf("unexpected entry[0]: %+v", entries[0])
	}
	if entries[0].Writers != "Karen McCullah Lutz, Kirsten Smith" {
		t.Fatalf("unexpected writers: %q", entries[0].Writers)
	}
}

func TestParseDetailDOM(t *testing.T) {
	sample := `<html><body>
		<table class="script-details"><tr><td>
			<b>IMSDb rating</b><br>&nbsp;&nbsp;<img src="/stars.gif"> (7 out of 10)<br>
			<b>Average user rating</b><br>&nbsp;&nbsp;(8.76 out of 10)<br>
			<b>Writers</b><br><a href="/writer.php?w=Quentin Tarantino">Quentin Tarantino</a><br>
			<b>Genres</b><br><a href="/genre/Crime">Crime</a><br><a href="/genre/Drama">Drama</a><br>
			<b>Script Date</b> : May 1993<br>
			<a href="/scripts/Pulp-Fiction.html">Read "Pulp Fiction" Script</a>
		</td></tr></table>
	</body></html>`

	meta := ParseDetail(sample)
	if meta.ScriptURL != "https://imsdb.com/scripts/Pulp-Fiction.html" {
		t.Fatalf("unexpected script url: %q", meta.ScriptURL)
	}
	if meta.ScriptDate != "May 1993" {
		t.Fatalf("unexpected script date: %q", meta.ScriptDate)
	}
	if len(meta.Genres) != 2 || meta.Genres[0] != "Crime" {
		t.Fatalf("unexpected genres: %+v", meta.Genres)
	}
	if meta.IMSDbRating == nil || *meta.IMSDbRating != 7.0 {
		t.Fatalf("unexpected imsdb rating: %+v", meta.IMSDbRating)
	}
}

func TestExtractScriptTextUnclosedHeadAndFooter(t *testing.T) {
	sample := `<html><body><table><tr><td class="scrtext">
		<pre><html>
		<head>
		<script>if (window != top) top.location.href = location.href;</script>
		<title>"PULP FICTION"</title>
		<body>
		<pre>
		<b>INT. COFFEE SHOP - MORNING</b>
		A normal Denny's coffee shop in Los Angeles.
		</pre>
		<table width="85%"><tr><td><b>Writers</b> : Quentin Tarantino <a href="/comments">User Comments</a></td></tr></table>
	</td></tr></table></body></html>`

	text := ExtractScriptText(sample)
	if !strings.Contains(text, "INT. COFFEE SHOP - MORNING") {
		t.Fatalf("missing scene heading in extracted text: %q", text)
	}
	if strings.Contains(text, "top.location.href") || strings.Contains(text, "User Comments") {
		t.Fatalf("leaked script or footer content: %q", text)
	}
}
