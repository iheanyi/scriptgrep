package parser

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/iheanyi/scriptgrep/internal/db"
)

var (
	sceneHeadingRe     = regexp.MustCompile(`(?i)^\s*(?:\d+[A-Z]?\s+)?((?:INT\.|EXT\.|INT\./EXT\.|EXT\./INT\.|I/E\.)[^\n]{0,110})$`)
	transitionSuffixRe = regexp.MustCompile(`(?i)\b(?:TO:|IN:|OUT:|ON:|UP:|SHOT:?|CUT:?)$`)
	charQualifierRe    = regexp.MustCompile(`(?i)\s*\((?:V\.?O\.?|O\.?S\.?|O\.?C\.?|CONT'?D|FILTERED|ON PHONE|ON TV|ON RADIO|SUBTITLED|WHISPERING|SHOUTING|PRE-LAP|OVER)[^)]*\)\s*`)
	trailingParenRe    = regexp.MustCompile(`\s*\([^)]*\)\s*$`)
	spacesRe           = regexp.MustCompile(`\s+`)
	digitsOnlyRe       = regexp.MustCompile(`^\d+[A-Z]?$`)
	invalidCharNameRe  = regexp.MustCompile(`[^A-Z0-9 '\-\.#/]`)
	inlineDialogueRe   = regexp.MustCompile(`^\s*([A-Z][A-Z0-9 '\-\.#]{0,28}(?:\s*\([^)]{1,18}\))?):\s+(\S.*)$`)
)

var nonCharacterCues = map[string]struct{}{
	"FADE IN": {}, "FADE OUT": {}, "FADE TO": {}, "FADE TO BLACK": {},
	"CUT TO": {}, "SMASH CUT TO": {}, "MATCH CUT TO": {}, "DISSOLVE TO": {},
	"WIPE TO": {}, "IRIS IN": {}, "IRIS OUT": {}, "BLACK": {}, "BLACK SCREEN": {},
	"TITLE CARD": {}, "TITLE": {}, "SUPER": {}, "SUPERIMPOSE": {}, "CONTINUED": {},
	"MORE": {}, "THE END": {}, "END": {}, "INTERCUT": {}, "MONTAGE": {},
	"END MONTAGE": {}, "FLASHBACK": {}, "END FLASHBACK": {}, "BACK TO SCENE": {},
	"LATER": {}, "CONTINUOUS": {}, "ANGLE ON": {}, "CLOSE ON": {}, "CLOSE UP": {},
	"WIDE SHOT": {}, "POV": {}, "INSERT": {}, "RESUME": {}, "OMITTED": {},
	"CREDITS": {}, "OPENING CREDITS": {}, "END CREDITS": {}, "MAIN TITLES": {},
	"MEANWHILE": {}, "NOTE": {}, "SFX": {}, "SOUND": {}, "MUSIC": {}, "CARD": {},
	"CHYRON": {}, "SUBTITLE": {}, "EXT": {}, "INT": {}, "SCENE": {}, "ACT": {},
	"PROLOGUE": {}, "EPILOGUE": {}, "THE NEXT DAY": {}, "THE NEXT MORNING": {},
	"LATER THAT NIGHT": {}, "MOMENTS LATER": {}, "SECONDS LATER": {},
}

var nonCharStopWords = map[string]struct{}{
	"MORNING": {}, "NIGHT": {}, "EVENING": {}, "AFTERNOON": {}, "LATER": {},
	"CONTINUOUS": {}, "FLASHBACK": {}, "MONTAGE": {}, "CREDITS": {}, "TITLES": {},
	"CHAPTER": {}, "MEANWHILE": {}, "SUPERIMPOSE": {}, "INTERCUT": {}, "OMITTED": {},
	"FADE": {}, "DISSOLVE": {}, "CUT": {}, "EXT": {}, "INT": {},
}

func NormalizeCharacterName(rawCue string) string {
	s := strings.TrimSuffix(strings.TrimSpace(rawCue), ":")
	s = charQualifierRe.ReplaceAllString(s, " ")
	s = trailingParenRe.ReplaceAllString(s, "")
	s = spacesRe.ReplaceAllString(strings.TrimSpace(s), " ")
	return s
}

func leadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func isValidCueCore(core string) bool {
	if len(core) < 2 || len(core) > 32 {
		return false
	}
	upper := strings.ToUpper(core)
	if _, bad := nonCharacterCues[upper]; bad {
		return false
	}
	if core != upper || invalidCharNameRe.MatchString(core) || digitsOnlyRe.MatchString(core) {
		return false
	}
	hasLetter := false
	for _, r := range core {
		if unicode.IsLetter(r) {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return false
	}
	// Avoid misclassifying short ALL-CAPS slug/time cards ("THREE YEARS LATER")
	words := strings.Fields(upper)
	if len(words) > 4 {
		return false
	}
	if len(words) >= 2 {
		for _, w := range words {
			if _, stop := nonCharStopWords[w]; stop {
				return false
			}
		}
	}
	return true
}

func nextNonEmpty(lines []string, start, maxBlankGap int) (int, string) {
	blanks := 0
	for idx := start; idx < len(lines); idx++ {
		if strings.TrimSpace(lines[idx]) == "" {
			blanks++
			if blanks > maxBlankGap {
				return -1, ""
			}
			continue
		}
		return idx, lines[idx]
	}
	return -1, ""
}

func isCharacterCueAt(lines []string, idx int) (bool, int) {
	line := lines[idx]
	stripped := strings.TrimSpace(line)
	if len(stripped) < 2 || len(stripped) > 44 {
		return false, -1
	}
	if sceneHeadingRe.MatchString(line) {
		return false, -1
	}
	// Allow trailing ":" only on short ALL-CAPS cues like "WREN:" (not transitions like "CUT TO:")
	hasColon := strings.HasSuffix(stripped, ":")
	if transitionSuffixRe.MatchString(stripped) {
		return false, -1
	}
	if !hasColon {
		last := stripped[len(stripped)-1]
		if strings.ContainsRune(".!?,;-", rune(last)) {
			if !strings.HasSuffix(stripped, "JR.") && !strings.HasSuffix(stripped, "SR.") &&
				!strings.HasSuffix(stripped, "II.") && !strings.HasSuffix(stripped, "III.") {
				return false, -1
			}
		}
	}

	core := NormalizeCharacterName(stripped)
	if !isValidCueCore(core) {
		return false, -1
	}

	indent := leadingSpaces(line)
	// Allow up to 2 blank lines between cue and dialogue for double-spaced scripts (e.g. 187, 25th Hour, Addams Family)
	maxGap := 2
	if indent < 8 {
		maxGap = 1
	}
	nextIdx, nextLine := nextNonEmpty(lines, idx+1, maxGap)
	if nextIdx < 0 || sceneHeadingRe.MatchString(nextLine) {
		return false, -1
	}
	nextStripped := strings.TrimSpace(nextLine)
	nextIndent := leadingSpaces(nextLine)

	// Next line shouldn't itself be another pure ALL-CAPS cue unless it's shouted short dialogue
	if nextIdx > idx+1 && nextStripped == strings.ToUpper(nextStripped) && !strings.HasPrefix(nextStripped, "(") {
		if isValidCueCore(NormalizeCharacterName(nextStripped)) {
			return false, -1
		}
	}

	// Case 1: Classic indented character cue (e.g. >=8 spaces)
	if indent >= 8 {
		// If there was a blank gap after the cue, make sure the following line looks like dialogue/parenthetical
		// (indented or parenthetical) and not a flush-left action paragraph.
		if nextIdx > idx+1 && nextIndent < 4 && !strings.HasPrefix(nextStripped, "(") {
			return false, -1
		}
		return true, nextIdx
	}

	// Case 2: Followed immediately by a parenthetical like "(quietly)"
	if strings.HasPrefix(nextStripped, "(") && strings.HasSuffix(nextStripped, ")") {
		return true, nextIdx
	}

	// Case 3: Unindented cue followed by indented mixed-case dialogue
	if nextIndent >= 4 && nextStripped != strings.ToUpper(nextStripped) {
		return true, nextIdx
	}

	// Case 4: Flush-left script format (e.g. Alien vs. Predator, Alien: Resurrection):
	// blank line before cue (or start of file), short 1-3 word ALL-CAPS name, followed by mixed-case dialogue.
	prevBlank := idx == 0 || strings.TrimSpace(lines[idx-1]) == ""
	words := strings.Fields(core)
	if prevBlank && len(words) <= 3 && nextStripped != strings.ToUpper(nextStripped) {
		// Ensure the next line isn't an action line starting with a different ALL-CAPS character name + verb
		// unless the cue explicitly ended in ":" or had a "(CONT'D)"/"(V.O.)" qualifier.
		return true, nextIdx
	}

	return false, -1
}

func parseInlineDialogue(line string) (string, string, bool) {
	m := inlineDialogueRe.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	rawCue := strings.TrimSpace(m[1])
	if transitionSuffixRe.MatchString(rawCue + ":") {
		return "", "", false
	}
	core := NormalizeCharacterName(rawCue)
	if !isValidCueCore(core) {
		return "", "", false
	}
	return core, strings.TrimSpace(m[2]), true
}

// ParseBlocks splits cleaned screenplay plain text into scene/dialogue/action blocks (~0.3-2 KB each).
func ParseBlocks(scriptText string, maxActionChars int) []db.Block {
	if strings.TrimSpace(scriptText) == "" {
		return nil
	}
	if maxActionChars <= 0 {
		maxActionChars = 1600
	}
	lines := strings.Split(scriptText, "\n")
	n := len(lines)
	var blocks []db.Block

	currentScene := ""
	var actionBuf []string
	actionStart := 1
	actionChars := 0

	flushAction := func(endLine int) {
		txt := strings.TrimSpace(strings.Join(actionBuf, "\n"))
		if txt != "" {
			blocks = append(blocks, db.Block{
				LineStart:     actionStart,
				LineEnd:       endLine,
				SceneHeading:  currentScene,
				BlockType:     "action",
				CharacterName: "",
				Text:          txt,
			})
		}
		actionBuf = nil
		actionChars = 0
	}

	for i := 0; i < n; {
		line := lines[i]
		stripped := strings.TrimSpace(line)
		lineNo := i + 1

		if stripped == "" {
			if len(actionBuf) > 0 && actionChars >= maxActionChars {
				flushAction(lineNo - 1)
			} else if len(actionBuf) > 0 {
				actionBuf = append(actionBuf, "")
			}
			i++
			continue
		}

		if sm := sceneHeadingRe.FindStringSubmatch(line); sm != nil {
			if len(actionBuf) > 0 {
				flushAction(lineNo - 1)
			}
			currentScene = spacesRe.ReplaceAllString(strings.TrimSpace(sm[1]), " ")
			actionStart = lineNo
			actionBuf = []string{stripped}
			actionChars = len(stripped)
			i++
			continue
		}

		// Pattern A: Inline "CHARACTER: dialogue..." (e.g. Aladdin, transcripts)
		if charName, firstText, ok := parseInlineDialogue(line); ok {
			if len(actionBuf) > 0 {
				flushAction(lineNo - 1)
			}
			dlgLines := []string{firstText}
			j := i + 1
			for j < n {
				dl := lines[j]
				dStrip := strings.TrimSpace(dl)
				if dStrip == "" || sceneHeadingRe.MatchString(dl) {
					break
				}
				if _, _, nextInline := parseInlineDialogue(dl); nextInline {
					break
				}
				if leadingSpaces(dl) < 4 {
					break
				}
				dlgLines = append(dlgLines, dStrip)
				j++
			}
			blocks = append(blocks, db.Block{
				LineStart:     lineNo,
				LineEnd:       j,
				SceneHeading:  currentScene,
				BlockType:     "dialogue",
				CharacterName: charName,
				Text:          strings.TrimSpace(strings.Join(dlgLines, "\n")),
			})
			i = j
			continue
		}

		// Pattern B: Standard / double-spaced / flush-left character cue + dialogue block
		if ok, dlgBegin := isCharacterCueAt(lines, i); ok {
			if len(actionBuf) > 0 {
				flushAction(lineNo - 1)
			}
			charName := NormalizeCharacterName(stripped)
			cueIndent := leadingSpaces(line)
			firstDlgIndent := leadingSpaces(lines[dlgBegin])
			hadGapAfterCue := dlgBegin > i+1
			dlgStart := lineNo
			var dlgLines []string
			j := dlgBegin
			lastNonBlankEnd := dlgBegin
			for j < n {
				dl := lines[j]
				dStrip := strings.TrimSpace(dl)
				if dStrip == "" {
					// In double-spaced scripts (blank line after cue), allow a single blank line between
					// continuation lines that keep the same dialogue indentation.
					if hadGapAfterCue && j+1 < n && strings.TrimSpace(lines[j+1]) != "" {
						nxt := lines[j+1]
						nxtIndent := leadingSpaces(nxt)
						if !sceneHeadingRe.MatchString(nxt) && nxtIndent >= max(6, firstDlgIndent-4) {
							if isCue, _ := isCharacterCueAt(lines, j+1); !isCue {
								j++
								continue
							}
						}
					}
					break
				}
				if sceneHeadingRe.MatchString(dl) {
					break
				}
				if j > dlgBegin {
					if isCue, _ := isCharacterCueAt(lines, j); isCue {
						break
					}
					if _, _, nextInline := parseInlineDialogue(dl); nextInline {
						break
					}
				}
				if cueIndent >= 12 && leadingSpaces(dl) <= 2 && !strings.HasPrefix(dStrip, "(") {
					break
				}
				dlgLines = append(dlgLines, dStrip)
				lastNonBlankEnd = j + 1
				j++
			}
			dlgText := strings.TrimSpace(strings.Join(dlgLines, "\n"))
			if dlgText != "" {
				blocks = append(blocks, db.Block{
					LineStart:     dlgStart,
					LineEnd:       lastNonBlankEnd,
					SceneHeading:  currentScene,
					BlockType:     "dialogue",
					CharacterName: charName,
					Text:          dlgText,
				})
				i = j
				continue
			}
		}

		if len(actionBuf) == 0 {
			actionStart = lineNo
		}
		actionBuf = append(actionBuf, stripped)
		actionChars += len(stripped) + 1
		if actionChars >= maxActionChars*2 {
			flushAction(lineNo)
		}
		i++
	}

	if len(actionBuf) > 0 {
		flushAction(n)
	}
	return blocks
}
