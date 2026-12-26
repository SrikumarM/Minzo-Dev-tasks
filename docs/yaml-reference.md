# YAML reference for the plugin tasks

This page shows how a pipeline uses the tasks of this repository: the step, its inputs, its outputs, and how the tasks behave. Each task has its own page with every input, every output and examples: see the [task index](tasks/README.md).

The pipeline language itself belongs to the server, [Minzo-Dev](https://github.com/SrikumarM/Minzo-Dev). Its own pages hold the full rules, and this page links to them:

- [Pipeline YAML reference](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/yaml-reference.md): stages, jobs, pools, steps and templates.
- [Plugin SDK](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/plugin-sdk.md): the `task.yaml` manifest, input types, handlers, importing and versions.
- [Expressions](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/expressions.md): conditions, `dependencies` and `stageDependencies`.
- [Logging commands](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/logging-commands.md): how a task sets outputs and masks values.
- [Variables](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/variables.md): secrets, output variables and environment mapping.

## Contents

- [A task step](#a-task-step)
- [Inputs](#inputs)
- [Writing values in YAML](#writing-values-in-yaml)
- [Outputs](#outputs)
- [changed and checkOnly](#changed-and-checkonly)
- [Secrets and masking](#secrets-and-masking)
- [Where a task runs](#where-a-task-runs)
- [Versions](#versions)
- [Importing and deleting tasks](#importing-and-deleting-tasks)
- [A worked pipeline](#a-worked-pipeline)

## A task step

A step runs a task with `task: <Name>@<major>` and gives its inputs under `inputs`:

```yaml
steps:
  - task: LinuxService@1
    name: web
    displayName: Start nginx
    condition: succeeded()
    continueOnError: false
    timeoutInMinutes: 5
    env:
      HTTPS_PROXY: http://proxy.example.test:3128
    inputs:
      name: nginx
      state: started
      enabled: true
```

| Key | What it does |
|---|---|
| `task` | The task and its major version, such as `LinuxService@1`. The major is the first number of the task's `version`; each task page shows the exact form. |
| `name` | The step's name. A step needs one for later steps and jobs to read its outputs. Letters, digits and `_`, not starting with a digit, and unique in the job. |
| `inputs` | The task's inputs, by the names on its page. Names are matched without regard to case, but write them as the page does. |
| `displayName` | The label in the log and the run's timeline. Without it the label is the task reference, such as `LinuxService@1`. |
| `condition` | When the step runs. The default is `succeeded()`: the step runs only when the earlier steps succeeded. A condition replaces that default, so wrap it in `and(succeeded(), ...)` to keep it. |
| `continueOnError` | `true` lets the job go on after the step fails; the step then ends as succeeded with issues. Default `false`. |
| `timeoutInMinutes` | Stops the step and fails it after this many minutes. `0`, the default, means no step limit (the job's limit still applies). Many tasks also have their own `timeout` input for each command they run. |
| `env` | Extra environment variables for the task's process, such as a proxy setting. `$(var)` macros in the values are expanded. |
| `enabled` | `false` skips the step. |
| `retryCountOnTaskFailure` | Runs the step again after a failure, up to this many times (at most 10). |

Every key is described in the server's [common step properties](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/yaml-reference.md#common-step-properties).

## Inputs

Every input has a type, shown in the Type column of the task's page. This is how each type is written:

| Type | YAML form | Example |
|---|---|---|
| `string` | One line of text. | `name: nginx` |
| `multiLine` | Text over several lines, written with `\|`. Many tasks take one item per line, and some also take items separated by commas. | see below |
| `boolean` | `true` or `false`, without quotes. | `enabled: true` |
| `int` | A whole number, without quotes. | `timeout: 120` |
| `pickList` | One of the values in the Allowed values column, written as the value, not the label. | `state: started` |
| `filePath` | A path on the agent. A relative path starts at the job's working folder, which holds the checked-out repository. Some certificate and key inputs also take the PEM text itself, as their help says. | `caPath: /etc/ssl/certs/registry-ca.pem` |
| `connection:<kind>` | The name of a service connection of that kind in the project, such as a `registry` or `kubernetes` connection. One name only. | `registry: my-registry` |

```yaml
steps:
  - task: LinuxApt@1
    inputs:
      name: |
        nginx
        curl
      state: present
      updateCache: true
      lockTimeout: 120
  - task: KubeInfo@1
    inputs:
      connection: my-cluster
      kind: Deployment
      name: web
      namespace: shop
```

Rules that hold for every task:

- **A required input** must be given and not empty, unless it has a default. A missing one is an error when the pipeline compiles, before any agent runs.
- **An optional input left out keeps that part of the machine as it is.** For example, LinuxService without `enabled` neither enables nor disables the unit. A few tasks set one whole setting from all their inputs together, and their help says so.
- **A pickList or boolean value** that is not allowed is a compile error.
- **`$(var)` macros** work in every input, so a value can come from a variable, a variable group or an earlier step's output: `password: $(dbPassword)`.

How inputs reach a task (as `INPUT_<NAME>` environment variables) is in the [Plugin SDK](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/plugin-sdk.md#input-types).

## Writing values in YAML

Some values need quotes so that YAML reads them as plain text:

| The value | Write it as | Why |
|---|---|---|
| Text with `: ` in it | `script: 'echo "changed: $(web.changed)"'` | Without quotes, `: ` starts a mapping and the file does not parse. |
| Text with ` #` in it | `pattern: 'worker #1'` | Without quotes, ` #` starts a comment and cuts the value. |
| A Windows path | `dest: C:\apps\web` or `dest: 'C:\apps\web'` | In double quotes, `\a` is an escape. Use no quotes or single quotes. |
| A program path with a space | `path: '"C:\Program Files\App\app.exe" --service'` | The outer single quotes keep the inner double quotes. |
| A file mode | `mode: '0644'` | Without quotes, YAML may read `0644` as the number 644. |
| A long hex key id | `id: '0x9DC858229FC7DD38854AE2D88D81803C0EBFCD88'` | Without quotes, YAML reads `0x...` as a number, which is too big. |
| A value that starts with `*`, `&`, `!`, `%`, `@`, `{` or `[` | `filter: '*.log'` | These characters have a meaning at the start of a YAML value. |

A `|` block keeps every line as written, and is the easy way to write a script or a list:

```yaml
steps:
  - bash: |
      echo "changed: $(web.changed)"
```

## Outputs

Every task sets the output `changed`, and many set more, listed in the Outputs table of the task's page. An output is a string. Some hold JSON, a comma-separated list or a number, as the page says.

Give the step a `name`, then read an output:

| Where | How |
|---|---|
| A later step of the same job, in an input or a script | `$(<step>.<output>)`, such as `$(web.changed)` |
| A later step's condition, same job | `variables['<step>.<output>']`, such as `eq(variables['conf.changed'], 'true')` |
| A job of the same stage that lists the job in `dependsOn` | `dependencies.<job>.outputs['<step>.<output>']` |
| A job of a later stage whose stage lists the stage in `dependsOn` | `stageDependencies.<stage>.<job>.outputs['<step>.<output>']` |

```yaml
jobs:
  - job: Pull
    steps:
      - task: DockerImagePull@1
        name: img
        inputs:
          name: nginx
          tag: '1.27'
      - script: echo "image id=$(img.imageId)"
  - job: Report
    dependsOn: Pull
    condition: and(succeeded(), eq(dependencies.Pull.outputs['img.changed'], 'true'))
    variables:
      imageId: $[ dependencies.Pull.outputs['img.imageId'] ]
    steps:
      - script: echo "a new image was pulled=$(imageId)"
```

A `$(<step>.<output>)` macro is replaced by the output's text before the script runs, so the text becomes part of the script. That is safe for a simple value such as `true`, a number or an id. An output that holds JSON, a command's output or other free text can hold quotes and other characters that break the script. Pass it through `env` instead, and quote the variable:

```yaml
steps:
  - task: DockerVolume@1
    name: share
    inputs:
      volumeName: app-share
  - bash: echo "$VOLUME" | jq -r '.Mountpoint'
    env:
      VOLUME: $(share.volume)
```

A deployment job, and a matrix or parallel job, put more in front of the key, such as `deploy_web-01.img.imageId` for a step of the `deploy` hook on the target `web-01`. The server's [expressions page](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/expressions.md#dependencies-and-stagedependencies) has every form.

A step cannot read its own outputs, and an output is set only when the step gets that far: a task that fails early may leave some outputs unset. `changed` is set also when the task fails after it made a change.

## changed and checkOnly

Every task follows the same contract:

- It reads the current state first and changes only what differs. A second run with the same inputs reports `changed` as `false`. Actions that are a change by nature, such as `state: restarted`, count as a change on every run.
- `changed` is `true` when the step changed something, and `false` when it did not.
- Every task that can change something has the input `checkOnly` (default `false`). With `checkOnly: true` the step logs each change as `Would ...`, makes none, and sets `changed` to what a real run would have reported. Use it to see what a run would do, or to fail a pipeline when a machine has drifted:

```yaml
steps:
  - task: LinuxService@1
    name: drift
    inputs:
      name: nginx
      state: started
      enabled: true
      checkOnly: true
  - bash: test "$(drift.changed)" = "false"
    displayName: Fail when nginx is not running and enabled
```

A `checkOnly` run usually needs only the rights to read the state. Some tasks need administrator rights even to read, such as the IIS tasks and the tasks that read Windows features or user rights; their pages say so.

## Secrets and masking

- **Give a secret through a secret variable**, never as text in the YAML: `password: $(dbPassword)`, where `dbPassword` is a secret of a variable group, or was set by an earlier step with `task.setvariable` and `isSecret=true`. The agent masks a secret's value as `***` in the step log.
- **The tasks hide what they know is a credential.** A task never logs its password inputs, and many also hide values that look like credentials, showing them as `(hidden)` or `***` in their log, diff and outputs. Each task page says what it hides.
- **The agent masks the log, not output variables.** An output a task sets is a plain output variable, not a secret. The agent reports it to the server, which stores it with the run, and later jobs can read it. The tasks keep their own password inputs out of their outputs. But an output that returns what a task read or ran holds whatever was there: the content of a file (LinuxSlurp, WinSlurp), the body of a response (LinuxUri, WinUri), the output of a command (LinuxCommand, LinuxShell and the like) or the values given to PlaySetFact. Do not point those at a secret.
- **A command line is visible on the machine.** A few tasks must pass a value on the command line of the tool they run (such as a Docker driver option). Other local users can see it in the process list while the command runs. Those tasks warn in the log when this happens.

How secrets work in the server is in [Variables: secret variables](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/variables.md#secret-variables) and [Logging commands: task.setsecret](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/logging-commands.md#tasksetsecret).

## Where a task runs

A task runs on the agent that runs its job, and changes that machine. There is no SSH or WinRM: to change a machine, install an agent on it. The Docker, Kubernetes and Helm tasks can also reach a Docker daemon or a cluster that their inputs name.

- **Platforms.** Each task page shows where the task runs: `linux-x64`, `windows-x64`, or both. The Play, Docker, Kube and Helm tasks run on both; the Linux tasks on Linux; the Win and WinIis tasks on Windows. A step on an agent that the task cannot run on fails, naming the handlers it has.
- **Pools and demands.** Send the job to the right agents with its pool and, where a pool mixes systems or roles, with demands:

```yaml
pool:
  name: web-servers
  demands:
    - Agent.OS -equals Linux
```

- **Tools on the agent.** The Docker tasks need the `docker` CLI on the agent's `PATH`, the Kubernetes tasks `kubectl` and the Helm tasks `helm`. Some Linux tasks need their package manager or tool, such as `apt-get`, `dnf` or `systemctl`. Each page lists them under Needs.
- **Rights.** Changing a machine needs rights. On Linux the packaged agent runs as the `minzo` user, so installing packages, managing services and editing files under `/etc` need an agent that runs as root (or a rule that lets that user do it). On Windows the agent must run as administrator.
- **Minimum agent.** An agent older than a task's minimum agent version fails the step and says which version it needs.
- **Many machines.** To change several machines, run a deployment job over an environment whose resources are their agents. See [environments and approvals](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/environments-and-approvals.md).

More on pools and demands: [pool](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/yaml-reference.md#pool).

## Versions

- A step names a major version: `LinuxService@1`.
- When the pipeline compiles, `Name@major` resolves to the **highest imported version of that major**, which is then pinned in the run's plan. With `1.0.0` and `1.1.0` imported, `@1` runs `1.1.0`.
- Importing a newer version changes new runs only. Queued and running runs, and reruns, keep the version they were planned with.
- A change that breaks existing pipelines gets a new major (`2.0.0`), and a pipeline uses it only by writing `@2`.
- Each task page shows the version this repository builds.

The full rules are in [Plugin SDK: versioning](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/plugin-sdk.md#versioning).

## Importing and deleting tasks

`bash build.sh` (it needs Docker) tests every task and writes one bundle per task to `dist/<Name>-<version>.zip`. A bundle holds the task's `task.yaml` and its programs.

To import:

- In the web UI, open **Agents > Tasks** and use **Import task**. It takes several zips at once and lists the tasks it imported. Importing needs the `tasks.import` permission.
- Or on the server: `minzo-server task import dist/LinuxService-1.1.0.zip`.

A version can be imported once. To change a task, raise its `version` in `task.yaml`, build, and import the new zip.

To delete an imported task, use **Delete** on **Agents > Tasks**, for one version or for the whole task with all its versions. It needs the `tasks.delete` permission. The server refuses to delete a version that a run which has not finished yet uses: wait for the run or cancel it, then delete again. Built-in tasks cannot be deleted. After the whole task is deleted, its name can be imported again.

The checks an import makes are in [Plugin SDK: importing a bundle](https://github.com/SrikumarM/Minzo-Dev/blob/main/docs/plugin-sdk.md#importing-a-bundle).

## A worked pipeline

This pipeline sets up a web server on a Linux agent and then checks it from another job. It installs nginx, copies its site file from the repository, starts nginx and keeps it on at boot, reloads it only when the site file changed, and then checks that the site answers.

```yaml
trigger:
  branches:
    include:
      - main

pool:
  name: web-servers
  demands:
    - Agent.OS -equals Linux

jobs:
  - job: Web
    displayName: Set up the web server
    steps:
      - checkout: self

      - task: LinuxApt@1
        name: pkg
        displayName: Install nginx
        inputs:
          name: nginx
          state: present
          updateCache: true
          cacheValidTime: 3600

      - task: LinuxCopy@1
        name: conf
        displayName: Copy the site file
        inputs:
          src: deploy/nginx/site.conf
          dest: /etc/nginx/conf.d/site.conf
          mode: '0644'
          owner: root
          group: root
          backup: true

      - task: LinuxService@1
        name: svc
        displayName: Start nginx at boot
        inputs:
          name: nginx
          state: started
          enabled: true

      - task: LinuxService@1
        displayName: Reload nginx for the new site file
        condition: and(succeeded(), eq(variables['conf.changed'], 'true'))
        inputs:
          name: nginx
          state: reloaded

      - bash: |
          echo "package changed: $(pkg.changed)"
          echo "site file changed: $(conf.changed), backup: $(conf.backupFile)"

  - job: Check
    displayName: Check the site
    dependsOn: Web
    variables:
      siteChanged: $[ dependencies.Web.outputs['conf.changed'] ]
    steps:
      - task: LinuxUri@1
        name: probe
        inputs:
          url: http://web.example.test/
          statusCode: '200'
          timeout: 30

      - task: PlayAssert@1
        inputs:
          variables: |
            status: $(probe.status)
          that: |
            status | int == 200
          successMsg: The site answers; the site file changed in this run = $(siteChanged)
```

What happens on the second run of the same commit: LinuxApt, LinuxCopy and the first LinuxService step report `changed` as `false`, the reload step is skipped because `conf.changed` is `false`, and the Check job runs as before.
