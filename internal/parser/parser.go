package parser

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/iheanyi/scriptgrep/internal/db"
)

var (
	sceneHeadingRe     = regexp.MustCompile(`(?i)^\s*(?:\d+[A-Z]?\s+)?((?:INT\.|EXT\.|INT\./EXT\.|EXT\./INT\.|I/E\.)[^\n]{0,110})$`)
	transitionSuffixRe = regexp.MustCompile(`(?i)(?:TO:|IN:|OUT:|ON:|UP:|SHOT:?|CUT:?)$`)
	charQualifierRe    = regexp.MustCompile(`(?i)\s*\((?:V\.?O\.?|O\.?S\.?|O\.?C\.?|CONT'?D|FILTERED|ON PHONE|ON TV|ON RADIO|SUBTITLED|WHISPERING|SHOUTING|PRE-LAP|OVER)[^)]*\)\s*`)
	trailingParenRe    = regexp.MustCompile(`\s*\([^)]*\)\s*$`)
	spacesRe           = regexp.MustCompile(`\s+`)
	digitsOnlyRe       = regexp.MustCompile(`^\d+[A-Z]?$`)
	invalidCharNameRe  = regexp.MustCompile(`[^A-Z0-9 '\-\.#/]`)
)

var nonCharacterCues = map[string]struct{}{
	"FADE IN": {}, "FADE OUT": {}, "FADE TO": {}, "FADE TO BLACK": {},
	"CUT TO": {}, "SMASH CUT TO": {}, "MATCH CUT TO": {}, "DISSOLVE TO": {},
	"WIPE TO": {}, "IRIS IN": {}, "IRIS OUT": {}, "BLACK": {}, "BLACK SCREEN": {},
	"TITLE CARD": {}, "SUPER": {}, "SUPERIMPOSE": {}, "CONTINUED": {}, "MORE": {},
	"THE END": {}, "END": {}, "INTERCUT": {}, "MONTAGE": {}, "END MONTAGE": {},
	"FLASHBACK": {}, "END FLASHBACK": {}, "BACK TO SCENE": {}, "LATER": {},
	"CONTINUOUS": {}, "ANGLE ON": {}, "CLOSE ON": {}, "CLOSE UP": {},
	"WIDE SHOT": {}, "POV": {}, "INSERT": {}, "RESUME": {}, "OMITTED": {}, "CREDITS": {},
}

func NormalizeCharacterName(rawCue string) string {
	s := charQualifierRe.ReplaceAllString(rawCue, " ")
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

func isCharacterCue(line, nextLine string) bool {
	if line == "" || strings.TrimSpace(nextLine) == "" {
		return false
	}
	stripped := strings.TrimSpace(line)
	if len(stripped) < 2 || len(stripped) > 42 {
		return false
	}
	if sceneHeadingRe.MatchString(line) {
		return false
	}
	last := stripped[len(stripped)-1]
	if strings.ContainsRune(".!?:,;-", rune(last)) {
		if !strings.HasSuffix(stripped, "JR.") && !strings.HasSuffix(stripped, "SR.") &&
			!strings.HasSuffix(stripped, "II.") && !strings.HasSuffix(stripped, "III.") {
			return false
		}
	}
	if transitionSuffixRe.MatchString(stripped) {
		return false
	}
	core := NormalizeCharacterName(stripped)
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

	indent := leadingSpaces(line)
	nextStripped := strings.TrimSpace(nextLine)
	nextIndent := leadingSpaces(nextLine)

	if indent >= 8 {
		return true
	}
	if strings.HasPrefix(nextStripped, "(") && strings.HasSuffix(nextStripped, ")") {
		return true
	}
	if nextIndent >= 4 && nextStripped != strings.ToUpper(nextStripped) {
		return true
	}
	return false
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

		nextLine := ""
		if i+1 < n {
			nextLine = lines[i+1]
		}
		if isCharacterCue(line, nextLine) {
			if len(actionBuf) > 0 {
				flushAction(lineNo - 1)
			}
			charName := NormalizeCharacterName(stripped)
			cueIndent := leadingSpaces(line)
			dlgStart := lineNo
			var dlgLines []string
			j := i + 1
			for j < n {
				dl := lines[j]
				dStrip := strings.TrimSpace(dl)
				if dStrip == "" || sceneHeadingRe.MatchString(dl) {
					break
				}
				dlNext := ""
				if j+1 < n {
					dlNext = lines[j+1]
				}
				if j > i+1 && isCharacterCue(dl, dlNext) {
					break
				}
				if cueIndent >= 12 && leadingSpaces(dl) <= 2 && !strings.HasPrefix(dStrip, "(") {
					break
				}
				dlgLines = append(dlgLines, dStrip)
				j++
			}
			dlgText := strings.TrimSpace(strings.Join(dlgLines, "\n"))
			if dlgText != "" {
				blocks = append(blocks, db.Block{
					LineStart:     dlgStart,
					LineEnd:       j,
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
