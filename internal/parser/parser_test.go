package parser

import "testing"

func TestParseBlocksNonStandardFormats(t *testing.T) {
	t.Run("double-spaced dialogue (187 / Addams Family / 25th Hour)", func(t *testing.T) {
		script := `INT. BEDROOM - DAY

     Gomez takes Morticia in his arms.

                             MORTICIA

               Gomez... the sun... il me perce
               comme un poignard.

                             GOMEZ

                      (wildly aroused)

               Tish... that's French!
`
		blocks := ParseBlocks(script, 1600)
		var speakers []string
		for _, b := range blocks {
			if b.BlockType == "dialogue" {
				speakers = append(speakers, b.CharacterName)
			}
		}
		if len(speakers) != 2 || speakers[0] != "MORTICIA" || speakers[1] != "GOMEZ" {
			t.Fatalf("expected [MORTICIA GOMEZ], got %v (blocks=%+v)", speakers, blocks)
		}
	})

	t.Run("inline colon dialogue (Aladdin)", func(t *testing.T) {
		script := `
(ALADDIN tumbles away.)

ALADDIN:    Gotta eat to live, gotta steal to eat
        Otherwise we'd get along!
GUARDS: WRONG!
`
		blocks := ParseBlocks(script, 1600)
		var speakers []string
		for _, b := range blocks {
			if b.BlockType == "dialogue" {
				speakers = append(speakers, b.CharacterName)
			}
		}
		if len(speakers) != 2 || speakers[0] != "ALADDIN" || speakers[1] != "GUARDS" {
			t.Fatalf("expected [ALADDIN GUARDS], got %v", speakers)
		}
	})

	t.Run("flush-left character cues (Alien vs. Predator / Alien: Resurrection)", func(t *testing.T) {
		script := `
She thumbs a button and leans over to PARSONS.

CASSIE (CONT'D)
How's it looking?

WREN:

Approved.
`
		blocks := ParseBlocks(script, 1600)
		var speakers []string
		for _, b := range blocks {
			if b.BlockType == "dialogue" {
				speakers = append(speakers, b.CharacterName)
			}
		}
		if len(speakers) != 2 || speakers[0] != "CASSIE" || speakers[1] != "WREN" {
			t.Fatalf("expected [CASSIE WREN], got %v", speakers)
		}
	})
}
