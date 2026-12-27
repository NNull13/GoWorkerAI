package cli

const coordinatorInitManifest = `# Tasks that run at once: one place per team member, so none of them waits idle.
max_slots: {{.Parallel}}

tools:
  - name: task.submit
    kind: hub
    workflows: [implement, frontend]
    max_children: 5

# Uncomment and edit a model to override the provider CLI's default.
profiles:
  coordinator:
    adapter: {{.Adapter}}
    # model: {{.Model "sonnet" "YOUR_CODEX_MODEL"}}
    access: read_only
    tools: [task.submit]
  designer:
    adapter: {{.Adapter}}
    # model: {{.Model "opus" "YOUR_CODEX_MODEL"}}
    access: read_only
{{- if .Both}}
  implementer-codex:
    adapter: codex
    # model: YOUR_CODEX_CODING_MODEL
    # Codex requires workspace-write access to edit files.
    access: edit_and_run
  implementer-claude:
    adapter: claude
    # model: sonnet
    access: edit
{{- else}}
  implementer:
    adapter: {{.Adapter}}
    # model: {{.Model "sonnet" "YOUR_CODEX_CODING_MODEL"}}
    access: {{.EditAccess}}
{{- end}}
  frontend:
    adapter: {{.Adapter}}
    # model: {{.Model "sonnet" "YOUR_CODEX_MODEL"}}
    access: {{.EditAccess}}
{{- if .Both}}
  reviewer-codex:
    adapter: codex
    # model: YOUR_CODEX_REVIEW_MODEL
    access: read_only
  reviewer-claude:
    adapter: claude
    # model: sonnet
    access: read_only
{{- else}}
  reviewer:
    adapter: {{.Adapter}}
    # model: {{.Model "sonnet" "YOUR_CODEX_REVIEW_MODEL"}}
    access: read_only
{{- end}}
  helper:
    adapter: {{.Adapter}}
    # model: {{.Model "haiku" "YOUR_CODEX_MODEL"}}
    access: {{.EditAccess}}

team:
  coordinator: {profile: coordinator, role: Coordinator, description: Plans work and queues child tasks.}
  designer: {profile: designer, role: Designer, description: Writes design reports.}
{{- if .Both}}
  implementer-codex: {profile: implementer-codex, role: Implementer, description: Implements changes with Codex.}
  implementer-claude: {profile: implementer-claude, role: Implementer, description: Implements changes with Claude Code.}
{{- else}}
  implementer: {profile: implementer, role: Implementer, description: Implements changes with {{.Provider}}.}
{{- end}}
  frontend: {profile: frontend, role: Frontend, description: Implements frontend changes.}
{{- if .Both}}
  reviewer-codex: {profile: reviewer-codex, role: Reviewer, description: Reviews diffs with Codex.}
  reviewer-claude: {profile: reviewer-claude, role: Reviewer, description: Reviews diffs with Claude Code.}
{{- else}}
  reviewer: {profile: reviewer, role: Reviewer, description: Reviews diffs with {{.Provider}}.}
{{- end}}
  helper: {profile: helper, role: Helper, description: Handles small and fully specified changes.}

workflows:
  implement:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: implement, type: agent, role: Implementer, prompt: "Implement the brief with the smallest correct change. Summarize the changed files and behavior for the reviewer."}
      - {id: check, type: check}
      - id: review
        type: agent
        role: Reviewer
{{- if not .Both}}
        # Turn this on once a second provider has a reviewer.
{{- end}}
        cross_provider: {{.Both}}
        from: [implement, check]
        prompt: "Review the changed files and check results. Do not edit files. Set verdict to changes only for problems that must be fixed, and list them in findings with file references. Set needs_human to true when a person should decide, and say why in risk_reasons."
        output:
          fields:
            - {name: verdict, type: string, required: true, max_bytes: 10, enum: [approve, changes]}
            - {name: findings, type: string, max_bytes: 4000}
            - {name: needs_human, type: boolean}
            - {name: risk_reasons, type: string, max_bytes: 1000}
        rework: {step: implement, when: {field: verdict, equals: changes}, max_rounds: 2}
      - {id: approve, type: approval, of: [implement, check, review], revise: implement, judge: review}

  frontend:
    projects: [{{.Project}}]
    inputs:
      brief: {type: string, required: true, max_bytes: 8000}
    steps:
      - {id: frontend, type: agent, role: Frontend, prompt: "Implement the frontend changes in the brief. Summarize the changed files and behavior for the reviewer."}
      - id: review
        type: agent
        role: Reviewer
        from: [frontend]
        prompt: "Review the changed files for usability, accessibility, and regressions. Do not edit files. Set verdict to changes only for problems that must be fixed, and list them in findings with file references. Set needs_human to true when a person should decide, and say why in risk_reasons."
        output:
          fields:
            - {name: verdict, type: string, required: true, max_bytes: 10, enum: [approve, changes]}
            - {name: findings, type: string, max_bytes: 4000}
            - {name: needs_human, type: boolean}
            - {name: risk_reasons, type: string, max_bytes: 1000}
        rework: {step: frontend, when: {field: verdict, equals: changes}, max_rounds: 2}
      - {id: approve, type: approval, of: [frontend, review], revise: frontend, judge: review}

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
          Reach the brief by launching child tasks. Use implement for general changes and frontend for UI changes.
          Split it only when that helps: one focused change is one task. Give each child a self-contained brief,
          because whoever does it sees nothing else. Launch with the task.submit tool, for example:
          goworker agent call task.submit --json '{"workflow":"implement","inputs":{"brief":"Describe the change here."}}'
          When a change builds on the work of an earlier child, pass that child's ID as base_task, next to workflow, once it has succeeded.
          Never approve or reject anything, and do not edit files. Return next wait while child tasks are open.
          When the brief is met or cannot be, return next done with a short summary of what was done and what is left.
        wake: {on: [child_finished, child_failed, out_of_scope, approval_decided], batch: 2m, max_wakes: 12}
        output:
          fields:
            - {name: next, type: string, required: true, max_bytes: 8, enum: [wait, done]}
            - {name: notes, type: string, max_bytes: 8000}
            - {name: summary, type: string, max_bytes: 4000}
`
