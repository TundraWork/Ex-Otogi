package chat

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	mediasvc "github.com/TundraWork/Ex-Otogi/pkg/media"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// Config is the module's settings.
type Config struct {
	Profiles      []ProfileConfig `json:"profiles" minItems:"1" ordered:"true" doc:"The agents. Each answers in the chats on its allowlist." summary:"provider,model,keywords,mention"`
	People        []PersonConfig  `json:"people,omitempty" doc:"People agents know by more than the name the platform gives them, and people you give a label to know them by. Everyone else is called by that name, has no note, and a threshold factor of 1."`
	Retention     otogi.Duration  `json:"retention,omitempty" default:"720h" doc:"How long threads and the chat transcript are kept." group:"What it sees"`
	Timeout       otogi.Duration  `json:"timeout,omitempty" default:"5m" doc:"The longest one reply may take, tool calls included." group:"Replies"`
	Tools         []string        `json:"tools,omitempty" format:"tool-module" doc:"Modules whose tools agents may use. Each gets a list of the chats where agents are offered its tools; a chat on none of them gets none." lists:"tools:" group:"Tools"`
	ToolReserve   *float64        `json:"tool_reserve,omitempty" minimum:"0" default:"2" doc:"When less of a reply's time is left than this many of its slowest model rounds, the agent stops calling tools and answers with what it has found. 0 calls tools until the time is up."`
	MaxMediaMB    int             `json:"max_media_mb,omitempty" minimum:"1" default:"20" unit:"MB" doc:"The largest picture or file the agent is shown, in megabytes; a larger one is named instead." group:"Media"`
	DescribedText int             `json:"described_text,omitempty" minimum:"1" default:"1000" unit:"characters" doc:"How many characters of a picture's or video's text the recent chat, quotes, and judgments keep; with as_text, the message being answered gets it all."`
	DescribeWait  DescribeWait    `json:"describe_wait,omitzero" doc:"How long a message waits for the media module to describe its media, for agents that read descriptions. Only a limit: a message waits no longer than its descriptions take, and one without media does not wait."`
}

// PersonConfig is what agents know about one person, and the operators'
// label for them, which agents never see.
type PersonConfig struct {
	User            string  `json:"user" minLength:"1" format:"actor" doc:"The person: the platform (qq or telegram), a colon, and their sender ID as a chat's People list shows it, such as telegram:user:123456789. A QQ ID is the same in every chat; the same person on another platform is another entry."`
	Label           string  `json:"label,omitempty" doc:"A name for you to know them by: the panel lists them by it. Agents never see it."`
	Name            string  `json:"name,omitempty" doc:"What agents call them, in place of the name the platform gives; that name follows in parentheses where it differs, since people mention them by it."`
	Note            string  `json:"note,omitempty" format:"text" doc:"Who they are, told to agents where they appear in the conversation: for example the owner, or a friend of the owner's who talks about VRChat. Agents may repeat it, in any chat the person is in."`
	ThresholdFactor float64 `json:"threshold_factor,omitempty" minimum:"0.1" maximum:"10" default:"1" doc:"Multiplies the judgment thresholds of their messages: below 1 their messages wake agents more easily, above 1 less. Past 1, judgments are not asked about their messages and never wake agents for them; mentions and replies still do."`
}

// person is what agents know about one person, from the people list.
type person struct {
	name   string  // what agents call them; "" for the name the platform gives
	note   string  // who they are
	factor float64 // multiplies the judgment thresholds of their messages
}

// people validates the people list and keys it by user.
func (c *Config) people() (map[string]person, error) {
	out := map[string]person{}
	var errs []error
	for i, pc := range c.People {
		field := fmt.Sprintf("people[%d].user", i)
		platform, id, ok := strings.Cut(pc.User, ":")
		switch {
		case !ok || platform == "" || id == "" || strings.ContainsFunc(pc.User, unicode.IsSpace):
			errs = append(errs, &otogi.SettingError{Path: field, Err: fmt.Errorf("%q: want the platform, a colon, and the sender ID, such as qq:user:7C2E04D1A9B35F86E0C4D2B17A9F3E58", pc.User)})
			continue
		case slices.ContainsFunc(c.People[:i], func(o PersonConfig) bool { return o.User == pc.User }):
			errs = append(errs, &otogi.SettingError{Path: field, Err: fmt.Errorf("%q is listed twice", pc.User)})
			continue
		}
		// The schema keeps a factor within 0.1 to 10; unset is 1. One line
		// each: a note is a line of a list the model reads.
		out[pc.User] = person{name: strings.Join(strings.Fields(pc.Name), " "), note: strings.Join(strings.Fields(pc.Note), " "), factor: cmp.Or(pc.ThresholdFactor, 1)}
	}
	return out, errors.Join(errs...)
}

// ProfileConfig configures one agent.
type ProfileConfig struct {
	Name          string         `json:"name" minLength:"1" doc:"Identifies the agent and names its allowlist. Its threads are stored under it, so it cannot be changed once saved. To replace a profile, add the other in one save and remove it in another." group:"Identity and triggers" groupdoc:"Who the agent is and what makes it answer."`
	Label         string         `json:"label,omitempty" doc:"When set, starts each reply in bold."`
	Keywords      []string       `json:"keywords" minItems:"1" doc:"A message starting with one, or a reply to the agent, triggers it. In a group with judge.wake on, they name the agent for the judgment, which decides whether the message talks to it; when the judgment fails, the keyword triggers it."`
	Mention       bool           `json:"mention,omitempty" doc:"A message mentioning the bot account triggers the agent too; a reply to a card or reminder the account sent for another module does not, though Telegram and QQ count it as one. Of several agents in a chat that set it, the first answers."`
	Provider      string         `json:"provider" minLength:"1" format:"llm-provider" doc:"A language model provider set in the panel under Models: the name of a Gemini provider, such as gemini, or of an OpenAI-compatible service, such as deepseek." group:"Model" groupdoc:"The language model that writes the replies."`
	Model         string         `json:"model" minLength:"1" format:"llm-model" images:"media.as_text" doc:"The provider's model ID."`
	Thinking      string         `json:"thinking,omitempty" enum:"minimal,low,medium,high" format:"llm-thinking" doc:"How much the model thinks before answering; unset is the model's default."`
	MaxOutput     int            `json:"max_output,omitempty" minimum:"1" doc:"The most tokens a reply may have; unset is the model's default."`
	Temperature   *float64       `json:"temperature,omitempty" minimum:"0" maximum:"2" doc:"Sampling temperature, 0 to 2; unset is the model's default (1 for Gemini). Higher is livelier, lower more predictable."`
	System        string         `json:"system,omitempty" format:"markdown" doc:"The system prompt: who the agent is and how it talks, in Markdown." group:"Prompt" groupdoc:"Who the agent is and how it talks."`
	OwnFormat     bool           `json:"own_format,omitempty" doc:"The system prompt does not say how to format a reply, leaving it to the agent's own: it asks neither for Markdown nor, with plain text, for plain text. What the model writes is still read as Markdown unless plain text is on."`
	PlainText     bool           `json:"plain_text,omitempty" doc:"Replies are plain text: the agent is not asked for Markdown, and what the model writes is sent as it is, unformatted, the label too. In QQ private chats a streamed reply is still shown as Markdown."`
	Quote         string         `json:"quote,omitempty" enum:"always,never,when_interrupted" default:"always" doc:"Whether a reply quotes the message it answers: always; never; or when_interrupted, only when the chat said something else after that message before the reply started. A sticker after the reply does the same." group:"Replies" groupdoc:"How a reply goes out."`
	Split         *SplitConfig   `json:"split,omitempty" doc:"Send a reply a paragraph a message, as people type in a chat: each paragraph after a blank line goes as a message of its own, after a pause. A reply with any formatting (bold, italics, a link, code), a table, a list, or a heading, or of more paragraphs than max_parts, goes as one, so an agent without plain_text splits only its unformatted replies. Being written, a streamed reply shows its first paragraph only. Only the first message has the label and quotes."`
	Sources       *bool          `json:"sources,omitempty" default:"true" doc:"End a reply that cites pages, after a web search, with a line linking them: Sources: title, …. Off, the reply ends with what the model wrote; chat.reply still records the pages."`
	FailureNotes  string         `json:"failure_notes,omitempty" enum:"everywhere,direct_chats" default:"everywhere" doc:"Where a reply says how it failed or that it has no answer (Sorry, I couldn't reply…, Cut short…, I can't answer that…, I have nothing to add.): everywhere; or direct_chats, so that in groups and channels a failed reply sends only what it wrote, or nothing. chat.reply records why either way."`
	Notes         *NotesConfig   `json:"notes,omitempty" doc:"A note ending each turn the model answers, by what started the turn, in that request only. A follow-up and a chime have one by default; other turns none."`
	Silent        bool           `json:"silent,omitempty" doc:"The agent may end any turn without replying: it has a tool, stay_silent, to send nothing. When to, or not to, is for its prompt and notes to say: with nothing saying so, the model decides on every turn, when called too."`
	Context       *int           `json:"context,omitempty" minimum:"0" default:"30" doc:"How many recent chat messages the agent sees; 0 for none." group:"What it sees" groupdoc:"How much of the chat and the thread each request carries."`
	History       *HistoryConfig `json:"history,omitempty" doc:"Give the agent read_chat, to read the chat's messages from before the recent ones it sees, as far back as the retention keeps them: by words they or their media's descriptions contain, by time, by who sent them, or these together. It reads the database and asks no model. The lines it returns name no media by ID, for examine_media or resend_media."`
	MaxTurns      int            `json:"max_turns,omitempty" minimum:"1" default:"40" doc:"How many turns of a thread are sent, newest kept."`
	Tools         []string       `json:"tools,omitempty" enum:"web_search,url_context,code_execution" doc:"Built-in tools the agent uses everywhere: web_search, the provider's search (cited Google Search on Gemini, multi-step on DeepSeek); url_context reads linked pages (Gemini, DeepSeek); code_execution runs code (Gemini). An OpenAI-compatible service runs only what its server_tools lists; saving an agent whose provider does not run a tool here is refused, except web_search and url_context that search answers. Only Gemini runs code_execution. Module tools: Tools, below." group:"Tools" groupdoc:"What the agent can look up or do while it answers."`
	Search        *SearchConfig  `json:"search,omitempty" doc:"Have other models answer web_search and url_context, for a provider without them, such as an OpenAI-compatible service other than DeepSeek: the agent gets them as functions, web_search and read_page, which the first of steps to answer runs with its own built-in search or page reading. They are then not sent to the provider, and judge.brief looks things up with them. Needs web_search or url_context in tools; each step must run what it answers, or saving is refused."`
	MaxToolRounds int            `json:"max_tool_rounds,omitempty" minimum:"1" default:"8" doc:"The most rounds of tool calls in one reply."`
	Judge         *JudgeConfig   `json:"judge,omitempty" doc:"Has the decision service judge, in groups, the messages no keyword, reply, or mention triggers. Needs the decision module." group:"Group chats" groupdoc:"When the agent speaks in a group without being called. Each person's threshold factor in People also changes how sure the judgment must be." requires:"decision"`
	Media         *MediaConfig   `json:"media,omitempty" doc:"Use the media module's descriptions: in the recent messages, the quoted message, and the wake judgment, and, with as_text, in place of the current message's media. Needs the media module, with the agent's chats on its describe list." group:"Media" groupdoc:"Pictures, videos, and stickers: how the agent reads them and which it may send." requires:"media/describe"`
	Memory        *MemoryConfig  `json:"memory,omitempty" doc:"Keep a memory of each chat on the agent's allowlist: messages it no longer sees are taken into it in batches by a model, each thing noted fading by its kind unless brought up again or recalled, and forgotten once faded. The agent reads it only by asking, with recall_memory, for what it wants to recall. Kept past the retention, until forgotten or removed from the database." group:"Memory" groupdoc:"What the agent remembers of each chat."`
}

// NotesConfig is the note ending a turn, by what started it: the triggers
// chat.reply records. Follow and Chime default to followNote and chimeNote:
// unset is the default, and set, empty included, is what is set.
type NotesConfig struct {
	Mention  string  `json:"mention,omitempty" doc:"A message mentioning the account."`
	Reply    string  `json:"reply,omitempty" doc:"A reply to the agent's message."`
	Keyword  string  `json:"keyword,omitempty" doc:"A message starting with the agent's keyword, private chats included."`
	Decision string  `json:"decision,omitempty" doc:"A group message the judgment found talking to the agent (judge.wake)."`
	Follow   *string `json:"follow,omitempty" default:"(Nobody named you: someone is carrying on the exchange with you. Keep it short.)" doc:"A follow-up (judge.follow)."`
	Chime    *string `json:"chime,omitempty" default:"(Nobody asked you; you chose to join in. Keep it short.)" doc:"Speaking up unasked (judge.chime)."`
}

// SplitConfig has an agent send its reply a paragraph a message.
type SplitConfig struct {
	MaxParts int             `json:"max_parts,omitempty" minimum:"2" default:"3" doc:"The most messages a reply goes as; one of more paragraphs goes as one. QQ takes at most 5 replies to one message in 5 minutes, a sticker after the reply included."`
	PauseMin *otogi.Duration `json:"pause_min,omitempty" default:"0.5s" doc:"The pause before a paragraph after the first, as if typed: from this, before one of no characters, rising evenly with its characters to pause_max."`
	PauseMax *otogi.Duration `json:"pause_max,omitempty" default:"3s" doc:"The pause before a paragraph of 100 characters or more. 0, with pause_min 0, sends them at once."`
}

// HistoryConfig gives an agent read_chat.
type HistoryConfig struct {
	Lines int `json:"lines,omitempty" minimum:"1" default:"40" doc:"The most lines one read_chat returns, those around each match included; past it, the newest are returned, and the agent is told where to read on from. Eku's main group keeps some 800 messages a day, 24,000 in 30 days."`
}

// defaultHistoryLines bounds one read_chat a history block leaves unbounded.
const defaultHistoryLines = 40

// MemoryConfig has an agent keep a memory of each chat it serves.
type MemoryConfig struct {
	Provider string              `json:"provider,omitempty" format:"llm-provider" doc:"The provider of the model that takes messages into the memory, and picks what the agent recalls unless recaller is set; unset is the agent's own."`
	Model    string              `json:"model,omitempty" format:"llm-model" doc:"That model; unset is the agent's own. Required with provider. A cheap, fast one does."`
	Thinking string              `json:"thinking,omitempty" enum:"minimal,low,medium,high" format:"llm-thinking" doc:"How much that model thinks; unset is minimal."`
	Batch    int                 `json:"batch,omitempty" minimum:"20" default:"100" doc:"How many messages out of the agent's sight are taken into its memory at once. Messages about to be pruned are taken however few."`
	Recaller *RecallerConfig     `json:"recaller,omitempty" doc:"Another model to pick, from the memory, what helps with what the agent wants to recall with recall_memory; unset is the model above. The reply waits for it, at most 30 seconds."`
	Recall   *MemoryRecallConfig `json:"recall,omitempty" doc:"Before each reply, ask the decision service which of the agent's memories bear on it: those about the people in the chat it sees, and those about the chat itself, up to 60. Up to 3 past the threshold end its turn, in that request alone. Needs the decision module."`
	Remember bool                `json:"remember,omitempty" doc:"Give the agent remember, to note something at once when someone asks it to remember it or corrects what it remembered, rather than when its batch is taken. The entry says who asked, and is about them; it fades like any other. On Eku's chats, DeepSeek called it for 24 of 24 lines asking it to remember something, and for none of 663 that did not."`
}

// RecallerConfig is the model that answers an agent's recall_memory.
type RecallerConfig struct {
	Provider string `json:"provider" minLength:"1" format:"llm-provider" doc:"A language model provider set in the panel under Models."`
	Model    string `json:"model" minLength:"1" format:"llm-model" doc:"The provider's model ID."`
	Thinking string `json:"thinking,omitempty" enum:"minimal,low,medium,high" format:"llm-thinking" doc:"How much that model thinks; unset is minimal."`
}

// MemoryRecallConfig has memories that bear on a reply brought to it.
type MemoryRecallConfig struct {
	Threshold float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" default:"0.8" doc:"How sure the judgment must be that a memory bears on the reply. On Eku's chats, 0.8 brought memories to 21 of 30 rounds that needed one, and to about 1 in 8 that needed none; 0.9 to 13 of 30, and almost none that needed none."`
}

// The memory settings a memory block leaves unset.
const (
	defaultMemoryThinking = "minimal"
	defaultMemoryBatch    = 100
	defaultMemoryRecall   = 0.8
)

// memoryModel is a model the memory asks, and how much it thinks.
type memoryModel struct {
	provider        llm.Provider
	model, thinking string
}

// memoryOf is a validated memory block.
type memoryOf struct {
	memoryModel             // takes messages into the memory
	recaller    memoryModel // answers recall_memory
	batch       int
	recall      float64 // how sure a memory must be judged to bear on a reply to be brought to it; 0 brings none
	remember    bool    // whether the agent has the remember tool
}

// MediaConfig has an agent read the media module's descriptions.
type MediaConfig struct {
	AsText   bool     `json:"as_text,omitempty" doc:"Give the model descriptions instead of the current and the quoted message's media, for a model that sees images poorly or not at all. Media left undescribed is named by its kind, not shown. Its examine_media is answered by the media module's models instead of showing it the media."`
	Stickers []int    `json:"stickers,omitempty" format:"sticker" doc:"Stickers, by number, it may send with send_sticker after its reply, one at most. With packs, these come first in its list. A kept sticker named by number can be sent too. Verified on QQ only."`
	Packs    []string `json:"packs,omitempty" format:"sticker-pack" doc:"Sticker packs, by ID, whose stickers it may send, each pack's by number after stickers; a sticker put in a pack is in its list from the next reply on. A pack not there is skipped."`
	// MaxStickers bounds the list an agent is shown before each reply.
	MaxStickers *int `json:"max_stickers,omitempty" minimum:"1" default:"50" doc:"The most stickers its list shows: past it, those first in it, stickers before packs, and chat.reply records how many were left out (stickers_hidden). The list is about fifty characters a sticker, in the cached part of the request after the system prompt, paid in full once after each change to it."`
	Resend      bool `json:"resend,omitempty" doc:"Give the agent resend_media, to send a picture or animation of this chat again, by the id its element shows (such as 2ce7ad), as a message of its own after its reply, when someone asks for it: one picture or sticker a reply. Only what the reply was shown can be sent, and only in its chat. The original is the media module's when it keeps it (its pictures), else fetched again, which fails once the platform's link expired, on QQ in about an hour. Videos and kept stickers are not resent."`
}

// SearchConfig has other models answer an agent's web_search and
// url_context.
type SearchConfig struct {
	Steps   []SearchStep   `json:"steps" minItems:"1" ordered:"true" doc:"The models that search and read pages, tried in order: when one fails, is blocked, or answers nothing, the next is tried. Saving is refused unless each runs those of web_search and url_context the agent lists: Gemini models run both."`
	Timeout otogi.Duration `json:"timeout,omitempty" default:"1m" doc:"The longest one search or reading may take, every step tried included; past it, the agent is told it failed."`
}

// SearchStep is one model that searches for an agent.
type SearchStep struct {
	Provider string `json:"provider" minLength:"1" format:"llm-provider" doc:"A language model provider set in the panel under Models, such as gemini."`
	Model    string `json:"model" minLength:"1" format:"llm-model" doc:"The provider's model ID, for example gemini-3.5-flash."`
	Thinking string `json:"thinking,omitempty" enum:"minimal,low,medium,high" format:"llm-thinking" doc:"The thinking level; empty is the model's default."`
}

// defaultSearchTimeout bounds one search a search block leaves unbounded.
const defaultSearchTimeout = time.Minute

// defaultMaxStickers is the most stickers an agent's list shows unless set:
// fifty lines, about two thousand characters. Eku's list on dsh was 27.
const defaultMaxStickers = 50

// packID is what a sticker pack's ID matches, as the media module checks.
var packID = regexp.MustCompile(mediasvc.PackIDPattern)

// JudgeConfig has the decision service judge group messages for an agent.
// Each block turns one judgment on.
type JudgeConfig struct {
	Rules      string            `json:"rules,omitempty" format:"text" doc:"What else counts, or does not, as talking to the agent: for example that its name is also a product people discuss."`
	Wake       *WakeConfig       `json:"wake,omitempty" doc:"Answer group messages talking to the agent that no trigger caught, such as its name in the middle of a sentence, or a thanks."`
	Follow     *FollowConfig     `json:"follow,omitempty" doc:"Keep up an exchange the agent is in: a group message carrying on what the agent said in the last ten messages is answered, though nobody names it. Reactions that need no reply are not, nor, with addressees, a message judged to talk to another member and not to the agent."`
	Wait       *WaitConfig       `json:"wait,omitempty" doc:"In groups, wait until the sender has finished, and answer what was said to the agent meanwhile together. A wait holds one of the process's workers, at most one per agent and group."`
	Brief      *BriefConfig      `json:"brief,omitempty" doc:"Before each reply, in any chat, ask whether the agent should look things up online before answering; when it should, the turn tells it to. Needs web_search or url_context in its tools."`
	Chime      *ChimeConfig      `json:"chime,omitempty" doc:"Speak up unasked: in a group where the agent is not in the conversation, a message it would like to add to is answered once the chat pauses, or once the chat has moved on by chime.within. Needs wait."`
	Stale      *StaleConfig      `json:"stale,omitempty" doc:"In groups, before a reply's first message goes out, when someone else spoke after the agent started it: ask whether whoever asked took the question back, or someone else already answered it, and if so do not send it. The agent then does not stream in groups, so nothing shows before the check."`
	Pace       *PaceConfig       `json:"pace,omitempty" doc:"How much the agent may follow up and speak up unasked against how much the others talk. Without this block, its defaults."`
	Addressees *AddresseesConfig `json:"addressees,omitempty" doc:"Judge whom each group message the wake judgment asks about talks to, among the members who spoke last and those it quotes or mentions, and show it in the to attribute of the chat lines of the agent's replies. A message it judges to talk to another member and not to the agent is no follow-up (judge.follow). Needs wake: the agent's own answer is the wake judgment."`
}

// AddresseesConfig configures judging whom group messages talk to.
type AddresseesConfig struct {
	People int     `json:"people,omitempty" minimum:"1" maximum:"9" default:"4" doc:"How many of the members who spoke last in the messages the judgment sees, the sender aside, each message is asked about. Those it quotes or mentions are asked about besides."`
	Mark   float64 `json:"mark,omitempty" minimum:"0" maximum:"1" default:"0.5" doc:"How sure the judgment must be that a message talks to a member for the chat lines to show it. An agent is shown when its wake judgment passed. With Jev, 0.4 shows about as many as 0.5 with Gemini Decision."`
	Others float64 `json:"others,omitempty" minimum:"0" maximum:"1" default:"0.7" doc:"How sure the judgment must be that a message talks to another member for it to be no follow-up (judge.follow), when it is less than mark sure the message talks to the agent. On Eku's chats, the messages to others she had followed up were judged 0.71 to 0.95 sure; one judged 0.52 was a member correcting her."`
}

// The addressees block of a profile that sets none of it; addresseesMost,
// the most people it may ask about, those the judgments see but the sender.
const (
	defaultAddresseesPeople = 4
	defaultAddresseesMark   = 0.5
	defaultAddresseesOthers = 0.7
	addresseesMost          = judgeHistory - 1
)

// PaceConfig configures the agent's share of a group chat: how much it
// follows up and speaks up unasked, against how much the others talk.
type PaceConfig struct {
	Memory   float64        `json:"memory,omitempty" minimum:"1" default:"50" doc:"After how many of the chat's messages one counts half as much. Those who stopped talking fade out with it: in a busy chat within minutes, in a slow one over hours. The share reads 8 times this many of the chat's last messages."`
	Silence  otogi.Duration `json:"silence,omitempty" default:"1m" doc:"Silence past the chat's normal pause counts as one more message per this much, so that a chat picked up hours later has mostly forgotten the last: some 4 hours leave its last few messages, 12 nothing."`
	PauseMax otogi.Duration `json:"pause_max,omitempty" default:"30m" doc:"The longest a pause may count as normal. The normal pause is how long the chat's longer pauses run: the 95th percentile of its last 20, estimated robustly on a log scale."`
	Alone    float64        `json:"alone,omitempty" minimum:"0" default:"0.5" doc:"How much the agent may follow up and speak up unasked with one person talking, as a multiple of what that person says, before its thresholds rise. Replies it was called for do not count."`
	Crowd    float64        `json:"crowd,omitempty" minimum:"0" default:"1.2" doc:"The multiple of a typical member's talk the agent may reach as more people talk: from alone towards this, never past it. Not less than alone."`
	Growth   float64        `json:"growth,omitempty" exclusiveMinimum:"0" default:"8" doc:"How many more people it takes to get two thirds of the way from alone to crowd. People count by how much each talks: two talking alike are two; one of them saying a word now and then, little more than one."`
	Step     float64        `json:"step,omitempty" minimum:"0" default:"0.3" doc:"How much the follow and chime thresholds rise for each typical member's worth of talk the agent is past what it may reach, up to 0.9. Higher holds it back sooner when it has been talking a lot."`
}

// The pace of a profile that sets none.
const (
	defaultPaceMemory   = 50.0
	defaultPaceSilence  = time.Minute
	defaultPacePauseMax = 30 * time.Minute
	defaultPaceAlone    = 0.5
	defaultPaceCrowd    = 1.2
	defaultPaceGrowth   = 8.0
	defaultPaceStep     = 0.3
)

// StaleConfig configures the check before a group reply goes out.
type StaleConfig struct {
	Threshold float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" default:"0.8" doc:"How sure the judgment must be, of either question, for the reply not to be sent."`
}

// ChimeConfig configures speaking up unasked.
type ChimeConfig struct {
	Threshold float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" default:"0.75" doc:"How sure the judgment must be that a message gives the agent something to add: anything past a reaction, private talk, an argument and the like, whether small talk, a topic it could add to, or something calling for it. It rises with how often the agent has followed up and spoken up unasked, as judge.pace says."`
	Still     float64 `json:"still,omitempty" minimum:"0" maximum:"1" default:"0.4" doc:"While the agent waits for the chat to pause before speaking up, each other message has the judgment say how sure it is that something is still there for it to add: that the topic has not moved on and nobody has said it. When the agent is due to speak, the last such answer must reach this, or it gives up. Lower keeps it speaking up through more of the chat."`
	Within    int     `json:"within,omitempty" minimum:"1" maximum:"9" default:"6" doc:"The most messages the agent waits through for the chat to pause before speaking up all the same; it waits 2 minutes at most either way. Under ten, so that the message it means to add to is still among those the judgments see."`
}

// defaultChimeWithin is the within of a chime block that sets none;
// chimeWithinMost, the most it may be, so that the message the agent means
// to add to is still among the judgeHistory the judgments see.
const (
	defaultChimeWithin = 6
	chimeWithinMost    = judgeHistory - 1
)

// BriefConfig configures the judgment asked before each reply.
type BriefConfig struct {
	Lookup float64 `json:"lookup,omitempty" minimum:"0" maximum:"1" default:"0.7" doc:"How sure the judgment must be that the agent should look things up before answering."`
}

// WaitConfig configures waiting for the sender to finish before answering.
type WaitConfig struct {
	Min otogi.Duration `json:"min,omitempty" default:"2s" doc:"How long to wait when the sender has finished. Messages arriving this close together are also judged in one request."`
	Max otogi.Duration `json:"max,omitempty" default:"20s" doc:"The longest wait, from the first message. At most half of timeout, which also bounds the reply."`
}

// The wait of a wait block that sets none.
const (
	defaultWaitMin = 2 * time.Second
	defaultWaitMax = 20 * time.Second
)

// WakeConfig configures answering messages judged to talk to the agent.
type WakeConfig struct {
	Threshold float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" default:"0.8" doc:"How sure the judgment must be that a message talks to the agent. When several agents pass, the surest answers."`
}

// FollowConfig configures answering messages judged to carry on an exchange
// with the agent.
type FollowConfig struct {
	Threshold float64 `json:"threshold,omitempty" minimum:"0" maximum:"1" default:"0.6" doc:"How sure the judgment must be that a message carries on the exchange with the agent. It rises with how often the agent has followed up and spoken up unasked, as judge.pace says."`
}

const (
	// defaultWake is the wake threshold of a wake block that sets none. Of
	// 160 of Eku's group messages labelled by hand, Gemini Decision woke her
	// at it on 10 that wanted her answer and on none that did not talk to
	// her; Jev on 7 and none, and at 0.7 on 9 and none. Thanks count as
	// talking to her and so wake her.
	defaultWake = 0.8
	// defaultFollow is the follow threshold of a follow block that sets none.
	defaultFollow = 0.6
	// defaultChime is the chime threshold of a chime block that sets none.
	// Of Eku's 290 live chime judgments of 2026-12-01 and 12-02, Gemini
	// Decision passed 15% at it, as many as at her threshold then; Jev,
	// asked on 242 of them, 18%.
	defaultChime = 0.75
	// defaultStill is the still threshold of a chime block that sets none.
	// Of Eku's 57 live still judgments of the same days, Gemini Decision
	// gave up at it on 23%, as many as at her threshold then; Jev on 5%.
	// Asked any of four ways, on 168, Gemini gave up two to three times as
	// often as Jev, so it is set by Gemini's.
	defaultStill = 0.4
	// defaultLookup is the lookup threshold of a brief block that sets none:
	// Eku's, live since 2026-11-18.
	defaultLookup = 0.7
	// defaultStale is the threshold of a stale block that sets none: Eku's
	// (2026-11-26), high so that a reply is rather sent than lost.
	defaultStale = 0.8
)

// profile is a validated agent.
type profile struct {
	ProfileConfig
	keywords []string
	context  int
	builtins []llm.ToolSpec
	provider llm.Provider
	wake     float64 // how sure a judgment must be to wake it; 0 when it is not judged
	follow   float64 // how sure a judgment must be that a message carries on its exchange; 0 when not judged
	chime    float64 // how sure a judgment must be that a message gives it something to add; 0 when not judged
	still    float64 // how sure a judgment must be, while it waits to speak up, that something is still there to add
	// chimeWithin is how many messages may come after the one the agent
	// waits to speak up on before it speaks without waiting for a pause;
	// chimeMax, the longest it waits all the same: chimeHoldMax, or half of
	// timeout, which also bounds the reply.
	chimeWithin int
	chimeMax    time.Duration
	pace        pace    // its share of the chat
	rules       string  // what else counts as talking to it, for judgments
	lookup      float64 // how sure a judgment must be that it should look things up first; 0 when not asked
	stale       float64 // how sure the check before a group reply goes out must be to hold it back; 0 when not checked
	// people is how many of the members who spoke last a judged message is
	// asked about, as whom it talks to; 0 when they are not judged. mark is
	// how sure that must be for the chat lines to show a member; others, for
	// a message to another member to be no follow-up.
	people       int
	mark, others float64
	// waitMin and waitMax bound how long it waits in groups for the sender
	// to finish; waitMax is 0 when it does not wait.
	waitMin, waitMax time.Duration
	resend           bool      // whether it may send a picture of the chat again with resend_media
	maxStickers      int       // the most stickers the agent's list shows
	history          int       // the most lines one read_chat returns; 0 when it has none
	sources          bool      // whether a grounded reply ends with its sources
	split            *splitOf  // nil when a reply goes as one message
	memory           *memoryOf // nil when it keeps no memory
	search           *searchOf // nil when its provider runs web_search and url_context itself
}

// title is what chats know the agent by: its label, or its name.
func (p *profile) title() string { return cmp.Or(p.Label, p.Name) }

// asText reports whether p's model gets media as descriptions rather than
// the media itself.
func (p *profile) asText() bool { return p.Media != nil && p.Media.AsText }

// toolsList names the allowlist of the chats where agents get a module's
// tools. Profile lists are named as their profiles, which may not start
// so.
func toolsList(module otogi.ModuleID) string { return "tools:" + string(module) }

// toolModules validates the modules whose tools agents may use.
func (c *Config) toolModules() ([]otogi.ModuleID, error) {
	var out []otogi.ModuleID
	var errs []error
	for i, t := range c.Tools {
		field := fmt.Sprintf("tools[%d]", i)
		switch {
		case slices.Contains(builtinTools, t):
			errs = append(errs, &otogi.SettingError{Path: field, Err: fmt.Errorf("%q is a built-in tool: set it on the profiles that use it", t)})
		case t == "" || strings.ContainsAny(t, " :/"):
			errs = append(errs, &otogi.SettingError{Path: field, Err: fmt.Errorf("%q: want a module ID", t)})
		case slices.Contains(out, otogi.ModuleID(t)):
			errs = append(errs, &otogi.SettingError{Path: field, Err: fmt.Errorf("%q is listed twice", t)})
		default:
			out = append(out, otogi.ModuleID(t))
		}
	}
	return out, errors.Join(errs...)
}

// DescribeWait is how long a message waits for its media's descriptions.
type DescribeWait struct {
	Judge otogi.Duration `json:"judge,omitempty" default:"15s" doc:"Before it is judged, at most, from its arrival. Then it is judged with what is described."`
	Reply otogi.Duration `json:"reply,omitempty" default:"30s" doc:"Before an agent answers it, at most, from its arrival; unset, 30s or half of timeout, whichever is less. At most half of timeout, which also bounds the reply."`
}

var builtinTools = []string{llm.BuiltinWebSearch, llm.BuiltinURLContext, llm.BuiltinCodeExecution}

// profiles validates the configuration and resolves providers.
func (c *Config) profiles(providers func(string) (llm.Provider, error)) ([]*profile, error) {
	if c.Retention == 0 {
		c.Retention = otogi.Duration(30 * 24 * time.Hour)
	}
	if c.Timeout == 0 {
		c.Timeout = otogi.Duration(5 * time.Minute)
	}
	if c.ToolReserve == nil {
		reserve := 2.0
		c.ToolReserve = &reserve
	}
	if c.MaxMediaMB == 0 {
		c.MaxMediaMB = 20
	}
	if c.DescribedText == 0 {
		c.DescribedText = 1000
	}
	if c.DescribeWait.Judge == 0 {
		c.DescribeWait.Judge = otogi.Duration(15 * time.Second)
	}
	if c.DescribeWait.Reply == 0 {
		// Within the check below, so that settings saved before it, with a
		// short timeout, still hold.
		c.DescribeWait.Reply = min(otogi.Duration(30*time.Second), c.Timeout/2)
	}
	var errs []error
	if c.Retention < 0 || c.Timeout < 0 {
		errs = append(errs, errors.New("retention and timeout must not be negative"))
	}
	switch {
	case c.DescribeWait.Judge < 0:
		errs = append(errs, &otogi.SettingError{Path: "describe_wait.judge", Err: errors.New("must not be negative")})
	case c.DescribeWait.Reply < 0:
		errs = append(errs, &otogi.SettingError{Path: "describe_wait.reply", Err: errors.New("must not be negative")})
	case c.DescribeWait.Reply > c.Timeout/2:
		errs = append(errs, &otogi.SettingError{Path: "describe_wait.reply", Err: fmt.Errorf("%s: at most half of timeout (%s), which also bounds the reply", time.Duration(c.DescribeWait.Reply), time.Duration(c.Timeout))})
	}
	if len(c.Profiles) == 0 {
		errs = append(errs, &otogi.SettingError{Path: "profiles", Err: errors.New("at least one is required")})
	}
	var out []*profile
	names, keywords := map[string]bool{}, map[string]string{}
	for i, pc := range c.Profiles {
		field := fmt.Sprintf("profiles[%d]", i)
		refuse := func(path string, err error) { errs = append(errs, &otogi.SettingError{Path: field + path, Err: err}) }
		p := &profile{ProfileConfig: pc, context: 30, sources: pc.Sources == nil || *pc.Sources}
		if pc.Context != nil {
			p.context = *pc.Context
		}
		if p.MaxTurns == 0 {
			p.MaxTurns = 40
		}
		if p.MaxToolRounds == 0 {
			p.MaxToolRounds = 8
		}
		switch {
		case pc.Name == "":
			refuse(".name", errors.New("required"))
		case strings.HasPrefix(pc.Name, "tools:"):
			refuse(".name", fmt.Errorf("%q: names starting with tools: are the lists of modules' tools", pc.Name))
		case names[pc.Name]:
			refuse(".name", fmt.Errorf("%q is used twice", pc.Name))
		}
		names[pc.Name] = true
		if len(pc.Keywords) == 0 {
			refuse(".keywords", errors.New("at least one is required"))
		}
		for j, k := range pc.Keywords {
			k = strings.TrimSpace(k)
			folded := strings.ToLower(k)
			switch {
			case k == "":
				refuse(fmt.Sprintf(".keywords[%d]", j), errors.New("empty keyword"))
			case keywords[folded] != "" && keywords[folded] != pc.Name:
				refuse(fmt.Sprintf(".keywords[%d]", j), fmt.Errorf("%q also belongs to profile %q", k, keywords[folded]))
			}
			keywords[folded] = pc.Name
			p.keywords = append(p.keywords, k)
		}
		if pc.Model == "" {
			refuse(".model", errors.New("required"))
		}
		if pc.Temperature != nil && (*pc.Temperature < 0 || *pc.Temperature > 2) {
			refuse(".temperature", fmt.Errorf("%v: want 0 to 2", *pc.Temperature))
		}
		if !slices.Contains([]string{"", "minimal", "low", "medium", "high"}, pc.Thinking) {
			refuse(".thinking", fmt.Errorf("%q: want minimal, low, medium, or high", pc.Thinking))
		}
		if p.context < 0 || p.MaxTurns < 0 || p.MaxOutput < 0 || p.MaxToolRounds < 0 {
			refuse("", errors.New("context, max_turns, max_output, and max_tool_rounds must not be negative"))
		}
		for j, t := range pc.Tools {
			if !slices.Contains(builtinTools, t) {
				refuse(fmt.Sprintf(".tools[%d]", j), fmt.Errorf("%q: want a built-in (%s); modules' tools are set in tools, per chat", t, strings.Join(builtinTools, ", ")))
				continue
			}
			p.builtins = append(p.builtins, llm.ToolSpec{Builtin: t})
		}
		if pc.Media != nil {
			for j, n := range pc.Media.Stickers {
				if n <= 0 {
					refuse(fmt.Sprintf(".media.stickers[%d]", j), fmt.Errorf("%d: want a sticker's number, as /sticker list shows it", n))
				}
			}
			for j, id := range pc.Media.Packs {
				if !packID.MatchString(id) {
					refuse(fmt.Sprintf(".media.packs[%d]", j), fmt.Errorf("%q: want a sticker pack's ID: lowercase letters, digits, and hyphens, starting with a letter or digit, at most 32", id))
				}
			}
			p.maxStickers = defaultMaxStickers
			if n := pc.Media.MaxStickers; n != nil {
				if p.maxStickers = *n; p.maxStickers < 1 {
					refuse(".media.max_stickers", errors.New("must be at least 1"))
				}
			}
			p.resend = pc.Media.Resend
		}
		if pc.Judge != nil {
			p.rules = strings.TrimSpace(pc.Judge.Rules)
			if pc.Judge.Wake != nil {
				p.wake = cmp.Or(pc.Judge.Wake.Threshold, defaultWake)
			}
			if a := pc.Judge.Addressees; a != nil {
				p.people, p.mark, p.others = cmp.Or(a.People, defaultAddresseesPeople), cmp.Or(a.Mark, defaultAddresseesMark), cmp.Or(a.Others, defaultAddresseesOthers)
				switch {
				case a.People < 0 || a.People > addresseesMost:
					refuse(".judge.addressees.people", fmt.Errorf("%d: want 1 to %d", a.People, addresseesMost))
				case pc.Judge.Wake == nil:
					refuse(".judge.addressees", errors.New("needs judge.wake: the agent's own answer is the wake judgment"))
				}
			}
			if pc.Judge.Follow != nil {
				p.follow = cmp.Or(pc.Judge.Follow.Threshold, defaultFollow)
			}
			if pc.Judge.Chime != nil {
				p.chime = cmp.Or(pc.Judge.Chime.Threshold, defaultChime)
				p.still = cmp.Or(pc.Judge.Chime.Still, defaultStill)
				p.chimeWithin = cmp.Or(pc.Judge.Chime.Within, defaultChimeWithin)
				if w := pc.Judge.Chime.Within; w < 0 || w > chimeWithinMost {
					refuse(".judge.chime.within", fmt.Errorf("%d: want 1 to %d", w, chimeWithinMost))
				}
			}
			pace, err := paceOf(pc.Judge.Pace)
			if err != nil {
				refuse(".judge.pace", err)
			}
			p.pace = pace
			if pc.Judge.Stale != nil {
				p.stale = cmp.Or(pc.Judge.Stale.Threshold, defaultStale)
			}
			if pc.Judge.Brief != nil {
				p.lookup = cmp.Or(pc.Judge.Brief.Lookup, defaultLookup)
				if !slices.Contains(pc.Tools, llm.BuiltinWebSearch) && !slices.Contains(pc.Tools, llm.BuiltinURLContext) {
					refuse(".judge.brief", errors.New("needs web_search or url_context in tools, to look things up with"))
				}
			}
			if w := pc.Judge.Wait; w != nil {
				p.waitMin, p.waitMax = cmp.Or(time.Duration(w.Min), defaultWaitMin), cmp.Or(time.Duration(w.Max), defaultWaitMax)
				switch {
				case p.waitMin < 0:
					refuse(".judge.wait.min", errors.New("must not be negative"))
				case p.waitMax < 0:
					refuse(".judge.wait.max", errors.New("must not be negative"))
				case p.waitMin > p.waitMax:
					refuse(".judge.wait.min", fmt.Errorf("%s is longer than max (%s)", p.waitMin, p.waitMax))
				case p.waitMax > time.Duration(c.Timeout)/2:
					refuse(".judge.wait.max", fmt.Errorf("%s: at most half of timeout (%s), which also bounds the reply", p.waitMax, time.Duration(c.Timeout)))
				}
			}
			if p.chime > 0 {
				p.chimeMax = min(chimeHoldMax, time.Duration(c.Timeout)/2)
				if p.waitMax == 0 {
					refuse(".judge.chime", errors.New("needs judge.wait, to wait for the chat to pause"))
				}
			}
		}
		if hc := pc.History; hc != nil {
			if p.history = cmp.Or(hc.Lines, defaultHistoryLines); p.history < 1 {
				refuse(".history.lines", fmt.Errorf("%d: want at least 1", hc.Lines))
			}
		}
		if sc := pc.Split; sc != nil {
			p.split = &splitOf{maxParts: cmp.Or(sc.MaxParts, defaultSplitParts), pauseMin: defaultSplitPauseMin, pauseMax: defaultSplitPauseMax}
			if sc.PauseMin != nil {
				p.split.pauseMin = time.Duration(*sc.PauseMin)
			}
			if sc.PauseMax != nil {
				p.split.pauseMax = time.Duration(*sc.PauseMax)
			}
			switch {
			case p.split.maxParts < 2:
				refuse(".split.max_parts", fmt.Errorf("%d: want at least 2", sc.MaxParts))
			case p.split.pauseMin < 0:
				refuse(".split.pause_min", errors.New("must not be negative"))
			case p.split.pauseMin > p.split.pauseMax:
				refuse(".split.pause_min", fmt.Errorf("%s is longer than pause_max (%s)", p.split.pauseMin, p.split.pauseMax))
			}
		}
		provider, err := providers(pc.Provider)
		if err != nil {
			refuse(".provider", err)
		}
		p.provider = provider
		if sc := pc.Search; sc != nil {
			s := &searchOf{timeout: cmp.Or(time.Duration(sc.Timeout), defaultSearchTimeout)}
			if s.timeout < 0 {
				refuse(".search.timeout", errors.New("must not be negative"))
			}
			if len(sc.Steps) == 0 {
				refuse(".search.steps", errors.New("at least one is required"))
			}
			for j, st := range sc.Steps {
				at := fmt.Sprintf(".search.steps[%d]", j)
				sp, err := providers(st.Provider)
				if err != nil {
					refuse(at+".provider", err)
				}
				if st.Model == "" {
					refuse(at+".model", errors.New("required"))
				}
				if !slices.Contains([]string{"", "minimal", "low", "medium", "high"}, st.Thinking) {
					refuse(at+".thinking", fmt.Errorf("%q: want minimal, low, medium, or high", st.Thinking))
				}
				s.steps = append(s.steps, searchStep{SearchStep: st, provider: sp})
			}
			p.builtins = slices.DeleteFunc(p.builtins, func(t llm.ToolSpec) bool {
				switch t.Builtin {
				case llm.BuiltinWebSearch:
					s.web = true
				case llm.BuiltinURLContext:
					s.read = true
				default:
					return false
				}
				return true
			})
			if !s.web && !s.read {
				refuse(".search", errors.New("needs web_search or url_context in tools, to answer"))
			}
			var need []string
			if s.web {
				need = append(need, llm.BuiltinWebSearch)
			}
			if s.read {
				need = append(need, llm.BuiltinURLContext)
			}
			for j, st := range s.steps {
				for _, name := range need {
					if st.provider != nil && !runsBuiltin(st.provider, name) {
						refuse(fmt.Sprintf(".search.steps[%d].provider", j), fmt.Errorf("provider %q does not run %s", st.Provider, name))
					}
				}
			}
			p.search = s
		}
		if provider != nil {
			for _, t := range p.builtins {
				switch {
				case runsBuiltin(provider, t.Builtin):
				case t.Builtin == llm.BuiltinCodeExecution:
					refuse(".tools", fmt.Errorf("%s: provider %q does not run it", t.Builtin, pc.Provider))
				default:
					refuse(".tools", fmt.Errorf("%s: provider %q does not run it; list it in the provider's server_tools if the service runs it, or set search to have other models answer it", t.Builtin, pc.Provider))
				}
			}
		}
		if mc := pc.Memory; mc != nil {
			mem := &memoryOf{memoryModel: memoryModel{provider: provider, model: pc.Model, thinking: cmp.Or(mc.Thinking, defaultMemoryThinking)}, batch: cmp.Or(mc.Batch, defaultMemoryBatch)}
			switch {
			case mc.Provider != "" && mc.Model == "":
				refuse(".memory.model", errors.New("required with provider"))
			case mc.Provider != "":
				mem.model = mc.Model
				if mem.provider, err = providers(mc.Provider); err != nil {
					refuse(".memory.provider", err)
				}
			case mc.Model != "":
				mem.model = mc.Model
			}
			if !slices.Contains([]string{"minimal", "low", "medium", "high"}, mem.thinking) {
				refuse(".memory.thinking", fmt.Errorf("%q: want minimal, low, medium, or high", mc.Thinking))
			}
			if mem.batch < 20 {
				refuse(".memory.batch", fmt.Errorf("%d: want at least 20", mc.Batch))
			}
			mem.recaller = mem.memoryModel
			if rc := mc.Recaller; rc != nil {
				mem.recaller = memoryModel{model: rc.Model, thinking: cmp.Or(rc.Thinking, defaultMemoryThinking)}
				if mem.recaller.provider, err = providers(rc.Provider); err != nil {
					refuse(".memory.recaller.provider", err)
				}
				if rc.Model == "" {
					refuse(".memory.recaller.model", errors.New("required"))
				}
				if !slices.Contains([]string{"minimal", "low", "medium", "high"}, mem.recaller.thinking) {
					refuse(".memory.recaller.thinking", fmt.Errorf("%q: want minimal, low, medium, or high", rc.Thinking))
				}
			}
			if mc.Recall != nil {
				mem.recall = cmp.Or(mc.Recall.Threshold, defaultMemoryRecall)
			}
			mem.remember = mc.Remember
			p.memory = mem
		}
		out = append(out, p)
	}
	return out, errors.Join(errs...)
}

// keyword reports whether text starts with one of the profile's keywords: as
// a word of its own, or directly followed by anything when the keyword ends
// in a CJK character, which needs no space.
func (p *profile) keyword(text string) bool {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, k := range p.keywords {
		n := utf8.RuneCountInString(k)
		end := 0
		for i := 0; i < n && end < len(text); i++ {
			_, size := utf8.DecodeRuneInString(text[end:])
			end += size
		}
		if !strings.EqualFold(text[:end], k) {
			continue
		}
		next, _ := utf8.DecodeRuneInString(text[end:])
		last, _ := utf8.DecodeLastRuneInString(k)
		if end == len(text) || unicode.IsSpace(next) || unicode.IsPunct(next) || unicode.IsSymbol(next) || cjk(last) {
			return true
		}
	}
	return false
}

func cjk(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// runsBuiltin says whether the provider runs the built-in tool itself; one
// that does not say runs none.
func runsBuiltin(p llm.Provider, name string) bool {
	r, ok := p.(llm.BuiltinRunner)
	return ok && r.RunsBuiltin(name)
}
