"use strict";

// What a new tool starts from. Each one is complete: it compiles and its example passes.

const toolSources = {
  blankGo: `package tool

import "strings"

// Input is what goes in.
type Input struct {
	Text string \`json:"text"\` // The text to count
}

// Output is what comes out.
type Output struct {
	Words int \`json:"words"\` // How many words it has
}

// Run does the work. Return an error to say what went wrong.
func Run(in Input) (Output, error) {
	return Output{Words: len(strings.Fields(in.Text))}, nil
}
`,
  blankPython: `from dataclasses import dataclass


@dataclass
class Input:
    text: str  # The text to count


@dataclass
class Output:
    words: int  # How many words it has


def run(data: Input) -> Output:
    # Raise an error to say what went wrong.
    return Output(words=len(data.text.split()))
`,
  calculate: `package tool

import (
	"errors"
	"math"
)

type Input struct {
	Net     float64 \`json:"net"\`      // Amount before tax
	TaxRate float64 \`json:"tax_rate"\` // Percent, like 21
}

type Output struct {
	Total float64 \`json:"total"\` // Amount to pay
}

func Run(in Input) (Output, error) {
	if in.Net < 0 {
		return Output{}, errors.New("the amount cannot be negative")
	}
	tax := in.Net * in.TaxRate / 100
	return Output{Total: math.Round((in.Net+tax)*100) / 100}, nil
}
`,
  ask: `package tool

import (
	"encoding/json"
	"fmt"
	"net/http"
)

type Input struct {
	Currency string \`json:"currency"\` // Three letters, like USD
}

type Output struct {
	Rate float64 \`json:"rate"\` // How many of them one euro buys
}

func Run(in Input) (Output, error) {
	res, err := http.Get("https://api.frankfurter.dev/v1/latest?symbols=" + in.Currency)
	if err != nil {
		return Output{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Output{}, fmt.Errorf("the API answered %s", res.Status)
	}
	var reply struct {
		Rates map[string]float64 \`json:"rates"\`
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return Output{}, err
	}
	return Output{Rate: reply.Rates[in.Currency]}, nil
}
`,
  whatsapp: `package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

type Input struct {
	Phone   string \`json:"phone"\`   // With country code: +34600111222
	Message string \`json:"message"\` // Plain text
}

type Output struct {
	MessageID string \`json:"message_id"\` // The one that WhatsApp gives
}

func Run(in Input) (Output, error) {
	if !strings.HasPrefix(in.Phone, "+") {
		return Output{}, errors.New("the phone needs its country code")
	}
	body, err := json.Marshal(map[string]any{
		"messaging_product": "whatsapp",
		"to":                in.Phone,
		"text":              map[string]string{"body": in.Message},
	})
	if err != nil {
		return Output{}, err
	}
	url := "https://graph.facebook.com/v21.0/" + os.Getenv("WHATSAPP_PHONE_ID") + "/messages"
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return Output{}, err
	}
	req.Header.Set("Authorization", "Bearer "+os.Getenv("WHATSAPP_TOKEN"))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return Output{}, err
	}
	defer res.Body.Close()
	var reply struct {
		Messages []struct{ ID string }
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return Output{}, err
	}
	if res.StatusCode != 200 || len(reply.Messages) == 0 {
		return Output{}, fmt.Errorf("WhatsApp answered %s", res.Status)
	}
	return Output{MessageID: reply.Messages[0].ID}, nil
}
`,
  telegram: `package tool

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
)

type Input struct {
	Chat string \`json:"chat"\` // Number of the chat
	Text string \`json:"text"\` // What to say
}

type Output struct {
	MessageID int \`json:"message_id"\` // The one that Telegram gives
}

func Run(in Input) (Output, error) {
	address := "https://api.telegram.org/bot" + os.Getenv("TELEGRAM_TOKEN") + "/sendMessage"
	res, err := http.PostForm(address, url.Values{"chat_id": {in.Chat}, "text": {in.Text}})
	if err != nil {
		return Output{}, errors.New("Telegram did not answer")
	}
	defer res.Body.Close()
	var reply struct {
		OK          bool
		Description string
		Result      struct {
			MessageID int \`json:"message_id"\`
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
		return Output{}, err
	}
	if !reply.OK {
		return Output{}, errors.New(reply.Description)
	}
	return Output{MessageID: reply.Result.MessageID}, nil
}
`,
  slack: `package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

type Input struct {
	Text string \`json:"text"\` // What to publish
}

type Output struct {
	Status string \`json:"status"\` // What Slack answered
}

func Run(in Input) (Output, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return Output{}, err
	}
	res, err := http.Post(os.Getenv("SLACK_WEBHOOK"), "application/json", bytes.NewReader(body))
	if err != nil {
		return Output{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Output{}, fmt.Errorf("Slack answered %s", res.Status)
	}
	return Output{Status: res.Status}, nil
}
`,
};

// toolStarts are the starting points. A description is a key of the texts, and an answer is what the
// service would say in the rehearsal of the example.
const toolStarts = {
  blank: { name: "my_tool", source: "blankGo", examples: [{ input: { text: "one two three" } }] },
  calculate: { name: "add_tax", source: "calculate", examples: [{ input: { net: 100, tax_rate: 21 }, output: { total: { is: "exactly", value: 121 } } }] },
  ask: { name: "exchange_rate", source: "ask", examples: [{ input: { currency: "USD" }, output: { rate: { is: "any" } } }] },
  whatsapp: {
    name: "send_whatsapp", source: "whatsapp", outside: true,
    examples: [{ input: { phone: "+34600111222", message: "Your order is ready" }, output: { message_id: { is: "exactly", value: "wamid.1" } }, answer: { status: 200, body: '{"messages": [{"id": "wamid.1"}]}' } }],
  },
  telegram: {
    name: "send_telegram", source: "telegram", outside: true,
    examples: [{ input: { chat: "123456", text: "The release is out" }, output: { message_id: { is: "exactly", value: 42 } }, answer: { status: 200, body: '{"ok": true, "result": {"message_id": 42}}' } }],
  },
  slack: {
    name: "post_to_slack", source: "slack", outside: true,
    examples: [{ input: { text: "The release is out" }, output: { status: { is: "exactly", value: "200 OK" } }, answer: { status: 200, body: "ok" } }],
  },
};

// A tool as a file is its code, with the rest in comments at the end. Without them it is any code.
const toolFileMark = "goworker:tool ";
const toolLanguages = { go: "go", py: "python" };

// toolFile writes a tool as a file. It names the keys, in the code, and never has their values.
function toolFile({ language, source, description, outside, examples }) {
  const comment = language === "go" ? "//" : "#";
  const rest = `${toolFileMark}${JSON.stringify({ description, outside, examples }, null, 1)}`;
  return `${source.trimEnd()}\n\n${rest.split("\n").map((line) => `${comment} ${line}`).join("\n")}\n`;
}

// readToolFile reads a file with code, or returns null when its name has another ending.
function readToolFile(fileName, text) {
  const [, base, ending] = fileName.match(/^(.*)\.(\w+)$/) ?? [];
  const language = toolLanguages[ending?.toLowerCase()];
  if (!language) return null;
  const letters = base.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^[^a-z]+|_+$/g, "").slice(0, 40);
  const draft = { language, source: text.replaceAll("\r\n", "\n").replace(language === "go" ? /^package \w+/m : /^$^/, "package tool"), description: "", outside: null, examples: [] };
  const comment = language === "go" ? "//" : "#";
  const at = draft.source.lastIndexOf(`\n${comment} ${toolFileMark}`);
  if (at >= 0) {
    try {
      const rest = JSON.parse(draft.source.slice(at + 1).trimEnd().split("\n").map((line) => line.slice(comment.length + 1)).join("\n").slice(toolFileMark.length));
      draft.description = String(rest.description ?? "");
      draft.outside = typeof rest.outside === "boolean" ? rest.outside : null;
      if (Array.isArray(rest.examples)) draft.examples = rest.examples;
      draft.source = `${draft.source.slice(0, at).trimEnd()}\n`;
    } catch {
      // Something else wrote that comment, so it stays in the code.
    }
  }
  return { name: letters || "my_tool", draft };
}
