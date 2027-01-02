# Benchmarks

What GoWorkerAI did in the tests before version 2.0.1, run on 1 and 2 January 2027. These are measurements of one setup, not a promise: another model, machine or kind of work gives other numbers. [Evaluation](EVALS.md) explains how to measure your own.

## Setup

| | |
| --- | --- |
| Main machine | Raspberry Pi with 4 ARM64 cores and 8 GB of memory, Linux, other services running on it |
| GoWorkerAI | Development builds between 2.0.0 and 2.0.1 |
| Agents | Claude Code 2.1.358, Codex CLI 0.180.0, Antigravity 1.6.7 |
| Models | The cheap ones of each provider: `sonnet`, `gpt-6.1-terra`, `gemini-4-neon-low` |
| Work | 28 cases: code fixes, features, conflicts, documents, mails and spreadsheets. In some, the right answer is to stop and ask |
| Score | Hidden tests that the agents never see, without a person who helps |

## Results with real agents

304 runs in one night, most of them with Antigravity alone.

| Team | Runs | Correct | Median time | 90 % ended within |
| --- | ---: | ---: | ---: | ---: |
| Antigravity alone | 279 | 238 (85 %) | 52 s | 86 s |
| Claude Code works, Codex reviews | 11 | 10 | 43 s | 85 s |
| Antigravity works, Claude Code reviews | 5 | 5 | 45 s | 63 s |
| Claude Code works, Antigravity reviews | 5 | 5 | 36 s | 60 s |
| Antigravity works, Codex reviews | 2 | 1 | | |
| Codex works, Antigravity reviews | 2 | 1 | | |
| **All** | **304** | **260 (86 %)** | **51 s** | **85 s** |

The teams of two have too few runs to compare them with each other, or with one agent alone.

**When the right answer was to stop,** because a change had a secret or touched a protected path, for example, it stopped in 36 of 36 runs.

**What went wrong in the other 44:**

| Runs | Cause | In 2.0.1 |
| ---: | --- | --- |
| 34 | Antigravity could not run commands on Linux, and ended without changes | Fixed. 2 of 2 correct when repeated |
| 7 | The result was in another language than the request, so its numbers did not match the sources | Fixed during the night. 6 of 6 correct after it |
| 2 | The agent did not get the rules of the folder | Fixed. 4 of 4 correct when repeated |
| 1 | The provider reached its usage limit | The task waits and goes on by itself |

**After the fixes,** with all the changes of 2.0.1 in, Antigravity did the cases again, one run each:

| Model in Antigravity | Cases | Correct | Median time | 90 % ended within |
| --- | ---: | ---: | ---: | ---: |
| `gemini-4-neon-low`, as in the night | 28, the whole set | 28 | 51 s | 78 s |
| `claude-sonnet-5-5-medium` | 10 of the set | 10 | 43 s | 56 s |

One run of each case is a small sample: it shows that the fixes work, not that every run will be correct.

## Load and recovery

These use simulated agents, which answer at once and cost nothing, so they measure GoWorkerAI itself.

| Test | Result |
| --- | --- |
| Endurance on the Raspberry Pi: 112 tasks, the service killed 6 times without warning, 4 usage limits | All the tasks ended well. No work lost or repeated |
| Large repository on a PC (Ryzen 9, Linux in WSL): 50,000 files, 2,000 commits, 3 tasks at a time | Slowest answer of the service 0.07 s. Delivery in 7 to 10 s. 46 MB of memory |
| A night with real agents on the Raspberry Pi | At most 49 MB of memory in each service. The agents use much more |

## GoWorkerAI on its own code

It also made changes for this version in its own repository, with larger models: `gpt-6.2-sol` and `claude-opus-5-6`, both at medium effort. One provider wrote, the other reviewed, and each change was approved one by one, sometimes after small corrections.

| | |
| --- | ---: |
| Tasks that got to work | 23 |
| Finished, and now in the product | 18 |
| Failed: the project tests did not pass | 3 |
| Failed: ran out of time, with seven agents and their tests at once on the same small machine | 2 |
| Median time of work of a finished task | 37 min (from 8 to 110) |
| Finished tasks where the reviewer sent the work back at least once | 16 of 18 |

The work of the five that failed was finished later, in a new task or by hand.

A short check before that, with the changes of 2.0.1 that were ready by then, ran 8 of the cases with the cheap models and the three providers: 7 were correct. In the other one, the reviewer said that a person had to decide, and the test approves by itself.

## What this does not say

- Whether a team does better work than one agent alone. It was not measured with enough runs.
- How the larger models do in the 28 cases. Those runs used the cheap ones.
- Cost. With a subscription, the agents do not report a price.
