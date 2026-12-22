package cli

const coordinatorInitManifest = `tools:
  - name: task.submit
    kind: hub
    workflows: [implement, frontend]
    max_children: 5

# Uncomment and edit a model to override the provider CLI's default.
profiles:
  coordinator:
    adapter: claude
    # model: sonnet
    access: read_only
    tools: [task.submit]
  designer:
    adapter: claude
    # model: opus
    access: read_only
  implementer-codex:
    adapter: codex
    # model: YOUR_CODEX_CODING_MODEL
    # Codex requires workspace-write access to edit files.
    access: edit_and_run
  implementer-claude:
    adapter: claude
    # model: sonnet
    access: edit
  frontend:
    adapter: claude
    # model: sonnet
    access: edit
  reviewer-codex:
    adapter: codex
    # model: YOUR_CODEX_REVIEW_MODEL
    access: read_only
  reviewer-claude:
    adapter: claude
    # model: sonnet
    access: read_only
  helper:
    adapter: claude
    # model: haiku
    access: edit

team:
  coordinator: {profile: coordinator, role: Coordinator, description: Plans work and queues child tasks.}
  designer: {profile: designer, role: Designer, description: Writes design reports.}
  implementer-codex: {profile: implementer-codex, role: Implementer, description: Implements changes with Codex.}
  implementer-claude: {profile: implementer-claude, role: Implementer, description: Implements changes with Claude Code.}
  frontend: {profile: frontend, role: Frontend, description: Implements frontend changes.}
  reviewer-codex: {profile: reviewer-codex, role: Reviewer, description: Reviews diffs with Codex.}
  reviewer-claude: {profile: reviewer-claude, role: Reviewer, description: Reviews diffs with Claude Code.}
  helper: {profile: helper, role: Helper, description: Handles small and fully specified changes.}

workflows:
  implement:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: implement, type: agent, role: Implementer, prompt: "Implement the brief with the smallest correct change. Summarize the changed files and behavior for the reviewer."}
      - {id: check, type: check}
      - {id: review, type: agent, role: Reviewer, cross_provider: true, from: [implement, check], prompt: "Review the changed files and check results. Report findings with file references."}
      - {id: approve, type: approval, of: [implement, check, review], revise: implement}

  frontend:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: frontend, type: agent, role: Frontend, prompt: "Implement the frontend changes in the brief. Summarize the changed files and behavior for the reviewer."}
      - {id: review, type: agent, role: Reviewer, from: [frontend], prompt: "Review the changed files for usability, accessibility, and regressions. Report findings with file references."}
      - {id: approve, type: approval, of: [frontend, review]}

  simple:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: help, type: agent, role: Helper, prompt: "Complete the small change described in the brief."}
      - {id: check, type: check}

  design:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: design, type: agent, role: Designer, prompt: "Write a design report for the brief. Cover the proposed approach, trade-offs, and verification."}

  review:
    projects: [{{.Project}}]
    inputs:
      diff: {type: string, required: true, max_bytes: 64000}
    steps:
      - {id: review, type: agent, role: Reviewer, prompt: "Review the supplied diff. Report findings in severity order with file references."}

  coordinate:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - id: coordinate
        type: agent
        role: Coordinator
        prompt: |
          Break the brief into concrete changes. Use implement for general changes and frontend for UI changes.
          Submit up to five child tasks with task.submit. Give each child a self-contained brief, for example:
          goworker agent call task.submit --json '{"workflow":"implement","inputs":{"brief":"Describe the change here."}}'
          Launch only changes that do not build on each other, and report the others: each needs base_task with the ID of the task it builds on, once that one has succeeded.
          Report the queued child tasks and any submission failures. Finish without waiting for the children.
`
