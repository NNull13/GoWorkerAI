# Connect a trigger, step by step

A trigger starts a workflow by itself: at a time, when a mail arrives, when something happens in GitHub, or when another program asks. This guide connects each kind from the window. For every field and the configuration file, see the [reference](CONFIGURATION.md#triggers).

| To start work when | Choose | You need |
| --- | --- | --- |
| A time comes | [On a schedule](#on-a-schedule) | Nothing |
| A branch of your project gets commits | [New commits](#new-commits) | Nothing |
| An issue gets a label | [GitHub issue](#github-issue) | The `gh` command, signed in |
| A pull request opens | [Pull request](#pull-request) | The `gh` command, signed in |
| A mail arrives | [Mail](#mail) | A mailbox and an [app password](#gmail) |
| Another workflow ends | [Another workflow](#another-workflow) | Two workflows in the same project |
| A script, a phone, n8n or GitHub sends a request | [Another program](#another-program) | A key that GoWorkerAI makes |

"The computer" below is the one where the daemon runs. If you use GoWorkerAI [on another machine](REMOTE.md), the branch, the `gh` command and the network that count are those of that machine.

## The steps that every trigger shares

You need a workflow with a project. Then:

1. Open **Workflows** and choose **Edit** on the card of the workflow.
2. Choose **+ Trigger**, at the top of the graph.
3. Choose what starts it, and fill in its fields. The sections below go one by one.
4. Say what each task should do, in the field of the workflow, such as **Task**. The buttons under **Insert, filled in at each start** add what the trigger brings, such as the subject of a mail.
5. Choose **Try it**. It reads the real source and shows which of the last items would start a task, with which text, and why the others would not. It starts nothing and spends no tokens.
6. Choose **Add**, then **Publish**, then **Confirm and publish**. The trigger does nothing until you publish it.

It is now in **Triggers**, below the cards of **Workflows**:

- **Ready**, or the time of its next start, means that it is on. An error says what to fix.
- **History** shows what it did with each item, and why it passed some over.
- **Start it now**, on a schedule, or **Run with…**, on the others, starts a real task without waiting. With **Run with…** you choose the commit, the issue or the mail. A request of another program has **Connect** in its place.
- **Pause** stops it and **Change start** edits it. Publish again after an edit.

Only what happens after you publish counts: old mail, issues and commits start nothing by themselves. Commits, GitHub and mail are checked once a minute, so give them that long.

**Only if** filters by words, sender or changed files without calling an agent, so what it leaves out costs nothing. **Advanced options** has the limits. A new trigger starts with **Tasks at once** at 1: the next task waits until the last one ends, and until you decide on it. A request of another program starts with 20 tasks per day instead.

## On a schedule

1. In **Repeat**, choose every day, Monday to Friday, every week, every month or every hour, and the **Time**. **Other (cron)** takes five values: `*/30 9-18 * * 1-5` is every half hour from 9:00 to 18:30, Monday to Friday.
2. Write what to do each time, such as "Look for dependencies with security updates".
3. Under **Advanced options**, check the **Time zone**, and choose what to do **If it was off at that time**: run once when it returns, wait for the next time, or run every missed time.

**Try it** shows the next 5 times.

## New commits

1. In **Branch**, write a branch of the project, such as `main`.
2. Keep the text that is proposed, or write your own.

Only the branch on the computer counts, and GoWorkerAI does not fetch: what others push counts once you pull it. Commits that arrive together start one task. To look only at some files, add under **Only if** the condition **Changed file**, **starts with**, `docs/`.

## Connect GitHub

GitHub issues and pull requests are read with the `gh` command, so GoWorkerAI never has your GitHub password or token. Do this once, on the computer where the daemon runs and with the same user:

1. Install [GitHub CLI](https://cli.github.com).
2. Run `gh auth login` and follow its questions.
3. Check that it sees the repository: `gh repo view OWNER/NAME`.
4. To work on pull requests of a private repository, Git needs access too, because the task downloads their changes from the remote `origin` of the project. In the folder of the project, `git ls-remote origin` must list branches without asking anything. If the address of `origin` starts with `https://`, run `gh auth setup-git`. With SSH, use a key that needs no passphrase or is in an agent.

If you installed `gh` after the [service](../README.md#keep-it-running), run `goworker service install` again when no task is running, so that the service finds it.

### GitHub issue

1. [Connect GitHub](#connect-github).
2. In the repository, create a label for this, such as `goworker`: **Issues**, **Labels**, **New label**.
3. In the trigger, write the **Repository** as `OWNER/NAME`, not its address, and the **Label**.
4. Publish, wait a minute, and then put the label on an open issue. A label put in the same minute in which you publish is missed without notice.

Only a label that someone with write access puts counts. To start another task with the same issue, take the label off and put it on again.

### Pull request

1. [Connect GitHub](#connect-github).
2. Use a workflow that starts from a pull request: in **+ New workflow**, the template **Review a pull request** is ready. In another workflow the task gets the title and the text, but not the changes.
3. In the trigger, write the **Repository** as `OWNER/NAME`, and in **Into the branch** the one that the pull requests go into, such as `main`.
4. Leave the number, `{{.number}}`, in the field of the pull request.
5. Publish, wait a minute, and then open a pull request.

Only pull requests of people with write access count. A draft waits until it is ready, unless you choose otherwise in **Drafts**. New commits in the same pull request do not start another task.

## Mail

GoWorkerAI reads the mailbox and starts a task for each mail of the senders that you allow. It never marks, moves or answers anything. It signs in with an **app password**: one that the provider makes for a single program and that you can cancel without changing your own.

An app password opens the whole mailbox, so an account only for GoWorkerAI is the safest choice. You can write to it from your usual address.

### Gmail

**First, get the app password.** It takes about five minutes, in a browser.

1. Sign in to the Google account that will receive the mail. If you have several, check the picture at the top right: the next steps must be in that one.
2. Open [your Google Account](https://myaccount.google.com), then **Security & sign-in**, and under **How you sign in to Google** turn on **2-Step Verification**. Finish all its steps, with your phone for example. Without it, Google does not offer app passwords.
3. Open [myaccount.google.com/apppasswords](https://myaccount.google.com/apppasswords). Google asks for your password again.
4. Write a name, such as `GoWorkerAI`, and create it.
5. Copy the 16 letters that Google shows. It shows them only once. If you lose them, remove that one and create another.

**If Google says "The setting you are looking for is not available for your account"**, check these, in this order:

| Cause | What to do |
| --- | --- |
| 2-Step Verification is off. A new account starts without it. | Finish step 2, and open the page again. |
| It uses only security keys. | Add another second step, such as a Google prompt or an authenticator app. |
| It is an account of a company, a school or another organization. | Use a personal account. |
| The account has Advanced Protection. | Use another account. |

These are the cases that [Google documents](https://support.google.com/accounts/answer/185833).

**Then, connect it.**

![The form of a mail trigger: mailbox, app password, who can start tasks, conditions and the text of the task](images/mail-trigger.png)

1. In the trigger, choose **Mail**.
2. **Mailbox**: the Gmail address.
3. **App password**: the 16 letters, with or without the spaces. Not the password of the account.
4. **Who can start tasks**: the addresses that you will write from, separated by commas. Mail from anyone else is ignored.
5. Choose **Try it**. It signs in, so it tells you now if the password is wrong. If the mailbox is empty, it says that it can be read.
6. Choose **Add**, **Publish** and **Confirm and publish**.
7. Wait a minute, and then send a mail from an allowed address. Within another minute, the task appears in **Tasks**.

There is no server to fill in and nothing to turn on in Gmail. To use only part of the mail, make a filter in Gmail that gives it a label, and write the label in **Mail folder**, under **Advanced options**.

Google cancels all app passwords when you change the password of the account. Then create another, and give it with **Change start**.

### iCloud

1. Turn on two-factor authentication for your Apple Account, if it is off.
2. Sign in at [account.apple.com](https://account.apple.com), and in **Sign-In and Security** choose **App-Specific Passwords**.
3. Generate one, with a name such as `GoWorkerAI`, and copy it.
4. Follow the steps to connect [Gmail](#gmail), with the iCloud address and this password.

Changing the password of the Apple Account cancels it. See the [page of Apple](https://support.apple.com/en-us/102654).

### Another provider

It needs IMAP with a password. Outlook.com no longer offers that. With another address, the window asks for two more fields:

- **IMAP server**: the incoming mail server that your provider gives you, such as `imap.example.com`.
- **Name of the verifier**: how GoWorkerAI knows that your server checked who sent the mail. Open a mail that you received, look at its source (**Show original** or **View source**), and find the first line that starts with `Authentication-Results:`. Copy the first word after it, without the semicolon. Here it is `mx.example.com`:

  ```text
  Authentication-Results: mx.example.com; dkim=pass header.d=example.org
  ```

If no mail has that line, the mailbox cannot be used.

### Answering by mail

The trigger only reads. To send mail, in **Tools** choose **New tool**, **Connect a service**, **Mail**. It asks for a password of its own, even for the same account. With Gmail, the same app password works in both places.

Take care when the mailbox is also in **Who can start tasks**: what it sends to itself arrives as a new mail, and can start one task after another without end. Leave the mailbox out of that list, or add a condition on the subject under **Only if** that the answers do not meet.

## Another workflow

1. In **When this workflow ends**, choose the one to wait for. It must be in the same project.
2. In **If it**, choose whether it ends well, fails, or ends in any way.
3. In the text, **What it answered** brings the answer of its last agent.

If the work of the first one goes into a branch by itself, this one waits until it is there. Two workflows cannot start each other.

## Another program

Anything that can send a web request can start a workflow: a script, Shortcuts on an iPhone, n8n, a form or GitHub. It sends the request to an address, with a key.

### Turn it on and make the key

1. Open **Settings** (the gear), and in **Requests from other programs** choose who can send:

   | Choose | When the program is |
   | --- | --- |
   | **Programs on this computer** | On the computer where the daemon runs |
   | **Also my network** | On another device of your network. See [From your network](#from-your-network) |
   | **Also from the internet** | Outside, such as GitHub. See [From the internet](#from-the-internet) |

2. **Save**, and **Confirm and publish**. It says **On, at port 8765**.
3. In the workflow, choose **+ Trigger** and **Another program**.
4. In **Example of what it sends**, paste the JSON that the program sends, such as `{"title": "Wrong date", "customer": "Ana"}`. Its fields become buttons that you can insert in the text. Without an example, the whole request goes into the task.
5. Choose **Try it**, **Add**, **Publish** and **Confirm and publish**.
6. In **Triggers**, the card of the trigger opens with its address. If not, choose **Connect**. Choose **Make the key** and copy it now, because it is not shown again.
7. Under **Example** there is a command ready to paste in a terminal. It answers `{"accepted":true,"duplicate":false}` and the task appears in **Tasks**.

In any other program, set up the request like this:

| Part | Value |
| --- | --- |
| Method | `POST` |
| Address | The one in **Connect**, which ends in `/hooks/` and the name of the trigger |
| Header `Authorization` | `Bearer KEY`, with your key |
| Header `Content-Type` | `application/json` |
| Body | The JSON with the fields of your example |

If the program may send the same request twice, add the header `Idempotency-Key` with something that names it, such as the number of the order. The second one starts nothing.

### From your network

1. In **Settings**, choose **Also my network**.
2. In **Connect**, choose **Copy certificate**, and save it as `goworker.pem` on the device that sends. Trust it there, or give it to the program. With curl it is `--cacert goworker.pem`, which the example has.
3. Use the address of **Connect**, which now starts with `https://`.

### From the internet

Your router stays closed: a tunnel that you run brings the requests. With [Tailscale Funnel](https://tailscale.com/kb/1223/funnel):

1. Install Tailscale on the computer and sign in.
2. Run `tailscale funnel 8765`. The first time it may ask you to turn on Funnel in your account. Leave it running.
3. Copy the address that it prints, such as `https://name.example.ts.net`.
4. In **Settings**, choose **Also from the internet**, paste it in **Address that the tunnel gives you**, without anything after the name, and save.

[Webhooks](CONFIGURATION.md#webhooks) compares it with `cloudflared`, which needs no account, and explains how to reach it only from your Tailscale network.

### From GitHub

Use this for what the [GitHub issue](#github-issue) and [Pull request](#pull-request) triggers do not cover, such as a comment. It needs the address [from the internet](#from-the-internet).

1. In the repository, open **Settings**, **Webhooks**, **Add webhook**.
2. **Payload URL**: the address of **Connect**.
3. **Content type**: `application/json`.
4. **Secret**: the key.
5. Choose only the events that you need, and **Add webhook**. GitHub sends a test called `ping`, which starts nothing.

To tell the events apart, add under **Only if** the condition **What happened (GitHub)**, **is**, `issue_comment`. Anyone who can comment in the repository writes that text, so keep your approval in the workflow.

## When it does not start

Look first at the state and the **History** of the trigger, in **Workflows**.

| What you see | What to do |
| --- | --- |
| Nothing, and no history | Check that you published the workflow, wait a minute, and check that it happened after you published. |
| The task is there, but pending | By default a project works on one task at a time, and one that waits for your decision counts. Decide on it, or [raise the limit](CONFIGURATION.md#common-changes). |
| **Waits for its last task to end** | **Tasks at once** is 1. End that task, or raise it in **Advanced options**. |
| **The mail server did not accept the address or the password** | Use the app password, not the one of the account, and check that it belongs to that address. If you changed the password of the account, create another. |
| **The password of the mailbox is missing** | Choose **Change start**, write it in **App password**, choose **Done** and publish. |
| A mail is ignored | Its sender must be in **Who can start tasks**, written the same. **Try it** says why it ignores each one. |
| **The mail server could not verify the sender** | The mail has no valid signature of its domain. Send it from the real mailbox of that address and not from a program that only writes the address. |
| **GitHub cannot be read** | Run `gh auth status` on the computer where the daemon runs, with its user. |
| **GitHub does not find that repository** | Write it as `OWNER/NAME`, and check that the account of `gh` can see it. |
| A label or a pull request is ignored | The person needs write access to the repository. **Try it** says why. |
| **The project has no branch …** | Create or pull the branch on the computer where the daemon runs. |
| A request gets `401` | The key is wrong or missing. The header is `Authorization: Bearer KEY`. |
| A request gets `422` | It lacks a field that the text of the task uses. Compare it with your example: names must be the same. |
| A request gets `429` or `503` | The trigger reached its limit or is paused. Send it again later. |

## From the terminal

Write the trigger in `goworker.yaml`. The [reference](CONFIGURATION.md#triggers) has an example of each kind. This one reads a mailbox:

```yaml
triggers:
  by-mail:
    source: mail
    project: my-app
    mail:
      address: bot@gmail.com
      from: [ana@example.com]
    limits: {max_open: 1}
    target:
      workflow: implement
      inputs:
        task: "{{.subject}}\n\n{{.body}}"
```

```sh
goworker config apply goworker.yaml     # publishes it, and asks
goworker triggers password by-mail      # only for mail: asks for the app password
goworker triggers key NAME              # only for another program: makes the key and shows it once
goworker triggers webhooks              # the addresses, and why the last request was refused
goworker triggers try by-mail           # what it would do, without starting anything
goworker triggers list                  # the state of each one
goworker triggers log by-mail           # what it did
```

What can reach you through a trigger, and where the passwords and keys are kept, is in [Security](SECURITY.md#mail-passwords).
