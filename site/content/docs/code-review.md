---
title: "Code review (a second model checks the agent's work)"
linkTitle: "Code review"
description: "Give a task a code reviewer: a separate, Dieter-managed harness reviews the agent's changes, and the findings appear in the conversation."
group: "Workflows"
weight: 28
slug: "code-review"
---

A conversation can have a **code reviewer**. A second model, on a harness you
choose once for your account, reviews the agent's changes and reports bugs,
security problems and significant performance problems. The agent asks for a
review when its change is complete, fixes what it agrees with, and tells you
which findings it rejects and why. You see every review in the conversation,
and you can start one yourself at any time.

## Choose the reviewer

**Enable code review by default** starts on for every project, including
projects you add later. To change it for your account, use **Code reviewer**
in Settings and choose **Save**, or run `dieter reviewer update --on-by-default off`.
Use `on` to turn it back on.

The setting syncs across your machines and apps.

- **Mac:** **Settings › Code reviewer**.
- **Android, iPhone and iPad:** **Settings › Conversations › Code reviewer**.
- **CLI:**

```sh
dieter reviewer show
dieter reviewer update --harness claude-code --model opus --depth quick
dieter reviewer update --harness codex --model gpt-5.5 --account Work
dieter reviewer update --instructions "We care about lock ordering and error paths."
dieter reviewer update --ignore "gen/**" --ignore "*.snap"
dieter reviewer update --on-by-default on
```

The setting holds:

- **Harness, model and effort.** Any harness in your catalog except Strix.
  Claude Code and Codex reviewers run on a [provider account](/docs/providers/):
  the one you pick, or the provider's default.
- **Depth.** **Quick** (the default) reviews the change in one pass and reads
  the code only to settle a doubt; it usually takes a minute or less. **Thorough**
  confirms every finding in the code first; it takes several minutes and uses
  more tokens, and finds more of the subtle problems.
- **Limits.** At most this many findings per review (default 6), a minimum
  confidence, and how many reviews the agent may request per task (default 3).
- **Extra instructions** for every review, and **ignored paths**. Lock files,
  minified files and generated code are always left out.

Until you save a setting, the reviewer is Claude Code with Opus, quick.

The model matters more than anything else: in our tests the strongest models
found every planted bug, while smaller models found far fewer and sometimes
reported problems that did not exist.

## Give a task the reviewer

- **Mac:** use **Code review** in the New Card sheet, or **Review** when
  you start a standalone chat, or later choose **Code review** in the **More**
  (⋯) menu of the conversation's header. A **Code review** badge shows next to
  the conversation's title while it is on.
- **Android, iPhone and iPad:** use **Code review** under **Access** when
  you create a task or chat, or later choose **Code review** in the
  conversation's menu. Schedules have the same switch.
- **CLI:**

```sh
dieter card create --project P --board B --title "Add retries" --workspace worktree --code-review
dieter chat create --project P --title "Fix the parser" --workspace project --code-review
dieter card reviewer CARD_ID on      # or off; takes effect at the next turn
dieter schedule create ... --code-review
```

New tasks, chats and schedules follow the account default, including those
created by agents and the CLI. You can override it for one item with the
creation switch or `--code-review=true` or `--code-review=false`. Existing
conversations and schedules keep their own switch. Scheduled cards follow
their schedule. Memory dreams and Strix scans run without the reviewer.

With the reviewer on, the agent gets a `request_code_review` tool and short
instructions: request a review when a change is complete and before reporting
the task done, fix the findings it agrees with, explain the ones it rejects,
and request another review after substantial fixes.

## Choose what to review

Choose **Review changes** in the Changes pane or its menu. Select a comparison,
choose **Preview changes** and check the files before you start. You can use
the selected file or commit when Changes offers one. The agent can make the
same choices through its `request_code_review` tool. A focus such as “check
the retry loop” guides the review within the selected change.

| Choose         | What the reviewer sees                                                                                                                                        |
| -------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Card workspace | A Dieter worktree includes commits since it branched from its base, plus local edits. A shared project checkout includes everyone's local edits against HEAD. |
| Local edits    | The chosen worktree's local edits. Supply a base to include commits since the common ancestor as well.                                                        |
| Commit         | One commit against its first parent, even for a merge. A root commit is compared with the empty tree.                                                         |
| Branch         | The changes from the common ancestor of base and head to the head commit. Use the actual PR base, including for stacked PRs.                                  |

Commit and branch comparisons use only committed files. Refs must exist on
the conversation's machine. Use a commit ID, HEAD, or an unambiguous local
or remote-tracking branch. Dieter does not fetch. For pending edits in a
linked Git worktree under the assigned workspace, choose **Local edits** and
enter the relative worktree path. A preview also suggests linked worktrees.
Other checkouts outside that root require committing the work or choosing
a conversation assigned to that checkout.

Use one literal repository-relative file or folder per line to narrow any
comparison. A rename matches either end. New files allowed by Git are included
in local edits. The snapshot uses final file contents on disk. If two people
changed the same file, a file filter includes both people's edits.

### From the CLI

```sh
dieter card review CARD_ID --preview
dieter card review CARD_ID --commit HEAD --wait
dieter chat review CHAT_ID --base origin/parent --head feature --path src --wait
dieter card review CARD_ID --working --path src --path tests --focus "retry loop" --wait
dieter card review CARD_ID --working --worktree tmp/my-pr --base origin/main --preview
dieter card reviews CARD_ID
```

Omit the target on a managed worktree to review the card workspace. On a
shared checkout, omitting it asks you or the agent to choose. Use `--working`
alone to include everyone's local changes. Add `--preview` to any comparison
to see a sample of the files and the revision without using a model call.
Repeat the same options with `--expected-revision REV` in place of `--preview`
to refuse a changed selection. The apps check this automatically.

## Read the findings

Each review card shows the comparison, reviewer, depth, summary and findings,
most severe first. Each finding gives the file and lines, an explanation of
when the problem happens, and often a suggested fix. Select a location for
a live change to open Changes. Historical comparisons and linked worktrees
show the location as text.

A follow-up on the same comparison marks findings **still open**, **new** or
**resolved**. Switching comparisons starts a new series. Files outside this
round cannot resolve previous findings. If the selection is clean, ignored
or unmatched, Dieter explains why no reviewer ran. This costs no round.
The agent sees a review you started with your next message.

## Where the review runs

The review runs on the conversation's own machine. Dieter takes a snapshot of
the workspace into a temporary checkout under `DIETER_HOME`, runs the reviewer
there with no access to Dieter's tools, and deletes the snapshot afterwards.
The agent's workspace, its index and its branch are never touched, and changes
the agent makes while the review runs don't affect it. Nothing leaves your
machine except the reviewer's own model requests, through your provider
account, exactly as for the agent's turns.

The reviewer's rubric is adapted from the open-source
[PR-Agent](https://github.com/The-PR-Agent/pr-agent) reviewer (MIT).
