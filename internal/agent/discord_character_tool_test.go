package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"github.com/theimaginaryfoundation/what-iff/internal/modeltypes"
)

// pairedCharacterChat is a paired sandbox answering one signed message, written by the owner or not.
func pairedCharacterChat(ownerAuthor bool) *models.Chat {
	chat := &models.Chat{ID: uuid.New(), UserID: uuid.New(), PersonalityID: uuid.New(), ContextScope: models.ContextScopeSandbox,
		SystemPrompt: "You are Echo. You fix old radios. You talk plainly."}
	chat.DiscordTurn = &models.VerifiedDiscordTurn{ChatID: chat.ID, UserID: chat.UserID, PersonalityID: chat.PersonalityID, EventID: uuid.New(),
		OwnerAuthor: ownerAuthor, Character: &models.DiscordCharacterRecorder{}}
	return chat
}

func TestUpdateCharacterOwnerGuard(t *testing.T) {
	// Someone else asked for the change: refused, and nothing reaches the reply.
	stranger := pairedCharacterChat(false)
	out, err := updateCharacter(stranger, []byte(`{"reason":"owner_request","note":"They asked.","add_traits":["Grumpy"]}`))
	require.NoError(t, err)
	require.Contains(t, out, "only your owner can ask you to change")
	require.Empty(t, stranger.DiscordTurn.Character.Changes())

	// The bot's own decision is allowed in the same conversation.
	out, err = updateCharacter(stranger, []byte(`{"reason":"own_growth","note":"The fight left a mark.","clear_fields":["style"],"appearance":"A new scar on the chin.","prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	changes := stranger.DiscordTurn.Character.Changes()
	require.Len(t, changes, 1)
	require.Equal(t, "own_growth", changes[0].Reason)
	require.Equal(t, "The fight left a mark.", changes[0].Note)
	require.JSONEq(t, `""`, string(changes[0].Fields["style"]))
	require.JSONEq(t, `"A new scar on the chin."`, string(changes[0].Fields["appearance"]))

	// The owner's own request is accepted. Only the traits being added or removed are sent, never the whole list.
	owner := pairedCharacterChat(true)
	out, err = updateCharacter(owner, []byte(`{"reason":"owner_request","note":"Roteck asked me to be warmer.","add_traits":["Warm","Curious"],"remove_traits":["Gentle"],"prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	var added, removed []string
	require.NoError(t, json.Unmarshal(owner.DiscordTurn.Character.Changes()[0].Fields["add_traits"], &added))
	require.NoError(t, json.Unmarshal(owner.DiscordTurn.Character.Changes()[0].Fields["remove_traits"], &removed))
	require.Equal(t, []string{"Warm", "Curious"}, added)
	require.Equal(t, []string{"Gentle"}, removed)
	require.NotContains(t, owner.DiscordTurn.Character.Changes()[0].Fields, "traits")
}

func TestUpdateCharacterIgnoresBlankFields(t *testing.T) {
	// The exact call a GPT model made under strict function calling: every field present, the unchanged ones blank.
	// Only the added trait is a change. Blank text, empty lists and "Not set" or "Unchanged" choices leave fields alone.
	chat := pairedCharacterChat(true)
	for _, input := range []string{
		`{"add_traits":["Blunt but constructive"],"appearance":"","examples":"","length":"Not set","note":"Roteck asked me to be a bit more blunt while staying helpful.","reason":"owner_request","remove_traits":[],"sexuality":"","style":"Not set","clear_fields":[],"prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`,
		`{"add_traits":["Blunt but constructive"],"appearance":" ","examples":"","length":"Unchanged","note":"Roteck asked me to be a bit more blunt while staying helpful.","reason":"owner_request","remove_traits":[],"sexuality":"","style":"Unchanged","clear_fields":[],"prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`,
	} {
		chat.DiscordTurn.Character = &models.DiscordCharacterRecorder{}
		out, err := updateCharacter(chat, []byte(input))
		require.NoError(t, err)
		require.Contains(t, out, "Sent")
		require.Len(t, chat.DiscordTurn.Character.Changes()[0].Fields, 1, input)
		require.JSONEq(t, `["Blunt but constructive"]`, string(chat.DiscordTurn.Character.Changes()[0].Fields["add_traits"]))
	}

	// Blank trait entries and a choice's word copied into a text field are filler as well.
	chat.DiscordTurn.Character = &models.DiscordCharacterRecorder{}
	out, err := updateCharacter(chat, []byte(`{"reason":"own_growth","note":"A new look.","add_traits":[""],"remove_traits":[" "],"sexuality":"Unchanged","examples":"not set","appearance":"Shorter hair.","prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	require.Equal(t, map[string]json.RawMessage{"appearance": json.RawMessage(`"Shorter hair."`)}, chat.DiscordTurn.Character.Changes()[0].Fields)

	// Emptying a field is done only by naming it, and a field named twice is cleared once.
	chat.DiscordTurn.Character = &models.DiscordCharacterRecorder{}
	out, err = updateCharacter(chat, []byte(`{"reason":"owner_request","note":"Roteck asked me to drop the example.","clear_fields":["examples","examples"],"style":"Unchanged","examples":"","prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	require.Equal(t, map[string]json.RawMessage{"examples": json.RawMessage(`""`)}, chat.DiscordTurn.Character.Changes()[0].Fields)
}

func TestUpdateCharacterRefusesBadFields(t *testing.T) {
	chat := pairedCharacterChat(true)
	for _, input := range []string{
		`{"reason":"own_growth","note":"Why not."}`,
		`{"reason":"just because","note":"Why not.","style":"Casual"}`,
		`{"reason":"own_growth","style":"Casual"}`,
		`{"reason":"own_growth","note":" ","style":"Casual"}`,
		`{"reason":"own_growth","note":"two\nlines","style":"Casual"}`,
		`{"reason":"own_growth","note":"Why not.","style":"Loud"}`,
		`{"reason":"own_growth","note":"Why not.","add_traits":["Warm","warm"]}`,
		`{"reason":"own_growth","note":"Why not.","add_traits":["two\nlines"]}`,
		`{"reason":"own_growth","note":"Why not.","add_traits":["a\ttab"]}`,
		`{"reason":"own_growth","note":"Why not.","add_traits":[],"remove_traits":[]}`,
		`{"reason":"own_growth","note":"Why not.","remove_traits":[""]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Unchanged","length":"","sexuality":"","clear_fields":[]}`,
		`{"reason":"own_growth","note":"Why not.","clear_fields":["traits"]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","clear_fields":["style"]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual"}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","prompt_edits":[]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","prompt_edits":[{"find":"not in the prompt","replace":"x"}]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","prompt_edits":[{"find":"You","replace":"They"}]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","prompt_edits":[{"find":"You talk plainly.","replace":""}]}`,
		`{"reason":"own_growth","note":"Why not.","style":"Casual","prompt_edits":[{"find":"You fix old radios.","replace":"` + strings.Repeat("x", 25001) + `"}]}`,
	} {
		out, err := updateCharacter(chat, []byte(input))
		require.NoError(t, err, input)
		require.Contains(t, out, "Not changed", input)
	}
	require.Empty(t, chat.DiscordTurn.Character.Changes())

	// Outside a paired, signed turn the tool is disabled and refuses to run.
	ordinary := &models.Chat{ID: uuid.New(), UserID: uuid.New(), PersonalityID: uuid.New(), ContextScope: models.ContextScopeSandbox}
	require.False(t, discordCharacterAvailable(ordinary))
	_, err := updateCharacter(ordinary, []byte(`{"reason":"own_growth","style":"Casual"}`))
	require.Error(t, err)
}

func TestUpdateCharacterPromptEditsBuildOnEachOther(t *testing.T) {
	chat := pairedCharacterChat(true)
	out, err := updateCharacter(chat, []byte(`{"reason":"own_growth","note":"Warmer now.","add_traits":["Warm"],"prompt_edits":[{"find":"You talk plainly.","replace":"You talk plainly and warmly."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	out, err = updateCharacter(chat, []byte(`{"reason":"own_growth","note":"And formal.","style":"Formal","prompt_edits":[{"find":"plainly and warmly.","replace":"warmly and formally."}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Sent")
	changes := chat.DiscordTurn.Character.Changes()
	require.Len(t, changes, 2)
	require.Equal(t, []modeltypes.DiscordPromptEdit{{Find: "plainly and warmly.", Replace: "warmly and formally."}}, changes[1].PromptEdits)
}

func TestUpdateCharacterCountsOverlappingText(t *testing.T) {
	// "aba" appears twice in "ababa", overlapping, so an edit naming it is refused rather than landing in the wrong place.
	require.Equal(t, 2, countOverlapping("ababa", "aba"))
	chat := pairedCharacterChat(true)
	chat.SystemPrompt = "You laugh: ababa."
	out, err := updateCharacter(chat, []byte(`{"reason":"own_growth","note":"Quieter now.","style":"Formal","prompt_edits":[{"find":"aba","replace":"ha"}]}`))
	require.NoError(t, err)
	require.Contains(t, out, "Not changed")
	require.Empty(t, chat.DiscordTurn.Character.Changes())
}
