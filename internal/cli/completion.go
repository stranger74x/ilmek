package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/internal/config"
)

func cmdCompletion(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("completion: expected shell name (bash, zsh, fish, or powershell)")
	}
	if args[0] == "-h" || args[0] == "--help" {
		printUsage(os.Stdout)
		return nil
	}
	if len(args) > 1 {
		return fmt.Errorf("completion: unexpected argument %q (expected bash, zsh, fish, or powershell)", args[1])
	}
	topics := helpTopicNames()
	spaceTopics := strings.Join(topics, " ")
	quotedTopics := "'" + strings.Join(topics, "', '") + "'"
	switch strings.ToLower(args[0]) {
	case "bash":
		_, err := fmt.Fprint(os.Stdout, strings.ReplaceAll(bashCompletionScript, "__TOPICS_SPACE__", spaceTopics))
		return err
	case "zsh":
		_, err := fmt.Fprint(os.Stdout, strings.ReplaceAll(zshCompletionScript, "__TOPICS_SPACE__", spaceTopics))
		return err
	case "fish":
		_, err := fmt.Fprint(os.Stdout, strings.ReplaceAll(fishCompletionScript, "__TOPICS_SPACE__", spaceTopics))
		return err
	case "powershell", "pwsh":
		_, err := fmt.Fprint(os.Stdout, strings.ReplaceAll(powershellCompletionScript, "__TOPICS_PS__", quotedTopics))
		return err
	default:
		return fmt.Errorf("completion: unknown shell %q (expected bash, zsh, fish, or powershell)", args[0])
	}
}

// cmdComplete is the hidden helper invoked by shell completion scripts to
// provide dynamic candidates (templates, languages, help topics) without
// duplicating XDG config path logic in shell code. It exits 0 silently on
// missing config so tab completion never prints errors into the user's prompt.
func cmdComplete(args []string) {
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "topics":
		for _, t := range helpTopicNames() {
			fmt.Println(t)
		}
	case "templates":
		dir, err := config.TemplatesDir()
		if err != nil {
			return
		}
		for _, name := range listAvailableTemplates(dir) {
			fmt.Println(name)
		}
	case "langs":
		tmpl := config.DefaultTemplate
		if len(args) > 1 && strings.TrimSpace(args[1]) != "" {
			tmpl = args[1]
		}
		tmplDir, err := config.TemplateDir(tmpl)
		if err != nil {
			return
		}
		for _, lang := range listAvailableLangs(filepath.Join(tmplDir, "langs")) {
			fmt.Println(lang)
		}
	}
}

const bashCompletionScript = `# bash completion for ilmek
# Install: ilmek completion bash > ~/.local/share/bash-completion/completions/ilmek
# Or eval: source <(ilmek completion bash)

_ilmek_completions() {
    local cur prev cmd i tmpl has_scope_flag eq_prefix=""
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    # Default bash COMP_WORDBREAKS splits "--flag=val" into "--flag", "=", "val".
    if [[ "${prev}" == "=" && ${COMP_CWORD} -ge 2 ]]; then
        prev="${COMP_WORDS[COMP_CWORD-2]}"
    elif [[ "${cur}" == "=" && ${COMP_CWORD} -ge 1 ]]; then
        prev="${COMP_WORDS[COMP_CWORD-1]}"
        cur=""
        eq_prefix="="
    fi

    local cmds="setup init sync up down status doctor run clean broker version format-lsp completion help"

    if [[ ${COMP_CWORD} -eq 1 ]]; then
        COMPREPLY=( $(compgen -W "${cmds}" -- "${cur}") )
        return 0
    fi

    cmd="${COMP_WORDS[1]}"

    case "${cmd}" in
        setup)
            case "${prev}" in
                --engine)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -W "podman docker" -- "${cur}") )
                    return 0
                    ;;
                --to)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -d -- "${cur}") )
                    return 0
                    ;;
                --tool)
                    return 0
                    ;;
            esac
            if [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "--engine --diff --tool --to" -- "${cur}") )
                return 0
            fi
            has_scope_flag=0
            for ((i=2; i < COMP_CWORD; i++)); do
                case "${COMP_WORDS[i]}" in
                    --diff|--tool|--tool=*|--to|--to=*) has_scope_flag=1 ;;
                esac
            done
            if [[ ${has_scope_flag} -eq 1 ]]; then
                COMPREPLY=( $(compgen -W "core templates" -- "${cur}") )
            fi
            ;;
        init)
            case "${prev}" in
                -t|--template)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -W "$(ilmek __complete templates 2>/dev/null)" -- "${cur}") )
                    return 0
                    ;;
                --project|--to)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -d -- "${cur}") )
                    return 0
                    ;;
                --tool)
                    return 0
                    ;;
            esac
            if [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "--project -t --template --list --diff --tool --to" -- "${cur}") )
                return 0
            fi
            tmpl=""
            for ((i=2; i < COMP_CWORD; i++)); do
                if [[ "${COMP_WORDS[i]}" == "-t" || "${COMP_WORDS[i]}" == "--template" ]]; then
                    if [[ "${COMP_WORDS[i+1]}" == "=" ]]; then
                        if (( i + 2 < COMP_CWORD )); then
                            tmpl="${COMP_WORDS[i+2]}"
                        fi
                    elif (( i + 1 < COMP_CWORD )); then
                        tmpl="${COMP_WORDS[i+1]}"
                    fi
                elif [[ "${COMP_WORDS[i]}" == --template=* ]]; then
                    tmpl="${COMP_WORDS[i]#--template=}"
                elif [[ "${COMP_WORDS[i]}" == -t=* ]]; then
                    tmpl="${COMP_WORDS[i]#-t=}"
                fi
            done
            COMPREPLY=( $(compgen -W "$(ilmek __complete langs "${tmpl}" 2>/dev/null)" -- "${cur}") )
            ;;
        sync|up|down|doctor)
            if [[ "${prev}" == "--project" ]]; then
                COMPREPLY=( $(compgen -P "${eq_prefix}" -d -- "${cur}") )
            elif [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "--project" -- "${cur}") )
            fi
            ;;
        status)
            if [[ "${prev}" == "--project" ]]; then
                COMPREPLY=( $(compgen -P "${eq_prefix}" -d -- "${cur}") )
            elif [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "--project -a --all --json" -- "${cur}") )
            fi
            ;;
        help)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "__TOPICS_SPACE__" -- "${cur}") )
            fi
            ;;
        completion)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -W "bash zsh fish powershell" -- "${cur}") )
            fi
            ;;
        run)
            if [[ ${COMP_CWORD} -eq 2 ]]; then
                COMPREPLY=( $(compgen -c -- "${cur}") )
            else
                COMPREPLY=( $(compgen -f -- "${cur}") )
            fi
            ;;
        broker)
            case "${prev}" in
                --engine)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -W "podman docker" -- "${cur}") )
                    return 0
                    ;;
                --socket)
                    COMPREPLY=( $(compgen -P "${eq_prefix}" -f -- "${cur}") )
                    return 0
                    ;;
            esac
            if [[ "${cur}" == -* ]]; then
                COMPREPLY=( $(compgen -W "--socket --engine" -- "${cur}") )
            fi
            ;;
    esac
}

complete -F _ilmek_completions ilmek
`

const zshCompletionScript = `#compdef ilmek
# zsh completion for ilmek
# Install: ilmek completion zsh > ~/.zfunc/_ilmek  (with fpath=(~/.zfunc $fpath) before compinit)

_ilmek() {
    local -a commands
    commands=(
        'setup:bootstrap ~/.config/ilmek, default config, templates and shims'
        'init:initialize a project from a template and sync shims'
        'sync:create missing shims for declared LSPs'
        'up:start the universal container for a project'
        'down:stop the universal container for a project'
        'status:show universal container and project routes'
        'doctor:check engine, compose, config, shims, and containers'
        'run:exec command with shims first on PATH'
        'clean:remove cached out-of-project files'
        'broker:run the host-side Unix socket broker for sandboxed editors'
        'version:print build version'
        'format-lsp:run the formatter language server'
        'completion:print shell completion script'
        'help:show usage or read an embedded doc topic'
    )

    if (( CURRENT == 2 )); then
        _describe 'command' commands
        return
    fi

    local cmd="${words[2]}"
    case "$cmd" in
        setup)
            _arguments \
                '--engine[OCI engine]:engine:(podman docker)' \
                '--diff[diff against binary defaults]' \
                '--tool[interactive diff tool]:command:' \
                '--to[export fresh defaults to directory]:directory:_directories' \
                '*:scope:(core templates)'
            ;;
        init)
            local state tmpl="" i
            for (( i = 3; i < CURRENT; i++ )); do
                if [[ "${words[i]}" == (-t|--template) ]] && (( i + 1 < CURRENT )); then
                    tmpl="${words[i+1]}"
                elif [[ "${words[i]}" == --template=* ]]; then
                    tmpl="${words[i]#--template=}"
                elif [[ "${words[i]}" == -t=* ]]; then
                    tmpl="${words[i]#-t=}"
                fi
            done
            _arguments \
                '--project[target project directory]:directory:_directories' \
                '(-t --template)'{-t,--template}'[template name]:template:->templates' \
                '--list[list available templates and languages]' \
                '--diff[diff project against template]' \
                '--tool[interactive diff tool]:command:' \
                '--to[export rendered template to directory]:directory:_directories' \
                '*:language:->langs'
            case "$state" in
                templates)
                    local -a tmpls
                    tmpls=(${(f)"$(ilmek __complete templates 2>/dev/null)"})
                    _describe 'template' tmpls
                    ;;
                langs)
                    local -a langs
                    langs=(${(f)"$(ilmek __complete langs "$tmpl" 2>/dev/null)"})
                    _describe 'language' langs
                    ;;
            esac
            ;;
        sync|up|down|doctor)
            _arguments '--project[project directory]:directory:_directories'
            ;;
        status)
            _arguments \
                '--project[project directory]:directory:_directories' \
                '(-a --all)'{-a,--all}'[include universal routes]' \
                '--json[output status as JSON]'
            ;;
        help)
            if (( CURRENT == 3 )); then
                local -a topics
                topics=(__TOPICS_SPACE__)
                _describe 'topic' topics
            fi
            ;;
        completion)
            if (( CURRENT == 3 )); then
                local -a shells
                shells=(bash zsh fish powershell)
                _describe 'shell' shells
            fi
            ;;
        run)
            shift 2 words
            (( CURRENT -= 2 ))
            _normal
            ;;
        broker)
            _arguments \
                '--socket[Unix socket path]:socket:_files' \
                '--engine[OCI engine]:engine:(podman docker)'
            ;;
    esac
}

_ilmek "$@"
`

const fishCompletionScript = `# fish completion for ilmek
# Install: ilmek completion fish > ~/.config/fish/completions/ilmek.fish

function __ilmek_init_template
    set -l tokens (commandline -opc)
    for i in (seq (count $tokens))
        if test "$tokens[$i]" = "-t" -o "$tokens[$i]" = "--template"
            set -l next (math $i + 1)
            if test $next -le (count $tokens)
                echo $tokens[$next]
                return
            end
        else if string match -qr '^--template=(.+)$' -- $tokens[$i]
            string replace -r '^--template=' '' -- $tokens[$i]
            return
        else if string match -qr '^-t=(.+)$' -- $tokens[$i]
            string replace -r '^-t=' '' -- $tokens[$i]
            return
        end
    end
end

complete -c ilmek -f

# Top-level subcommands
complete -c ilmek -n "__fish_use_subcommand" -a setup -d "Bootstrap ~/.config/ilmek, config, templates and shims"
complete -c ilmek -n "__fish_use_subcommand" -a init -d "Initialize a project from a template and sync shims"
complete -c ilmek -n "__fish_use_subcommand" -a sync -d "Create missing shims for declared LSPs"
complete -c ilmek -n "__fish_use_subcommand" -a up -d "Start the universal container for a project"
complete -c ilmek -n "__fish_use_subcommand" -a down -d "Stop the universal container for a project"
complete -c ilmek -n "__fish_use_subcommand" -a status -d "Show universal container and project routes"
complete -c ilmek -n "__fish_use_subcommand" -a doctor -d "Check engine, compose, config, shims, and containers"
complete -c ilmek -n "__fish_use_subcommand" -a run -d "Exec command with shims first on PATH"
complete -c ilmek -n "__fish_use_subcommand" -a clean -d "Remove cached out-of-project files"
complete -c ilmek -n "__fish_use_subcommand" -a broker -d "Run the host-side Unix socket broker for sandboxed editors"
complete -c ilmek -n "__fish_use_subcommand" -a version -d "Print build version"
complete -c ilmek -n "__fish_use_subcommand" -a format-lsp -d "Run the formatter language server"
complete -c ilmek -n "__fish_use_subcommand" -a completion -d "Print shell completion script"
complete -c ilmek -n "__fish_use_subcommand" -a help -d "Show usage or read an embedded doc topic"

# setup
complete -c ilmek -n "__fish_seen_subcommand_from setup" -l engine -xa "podman docker" -d "OCI engine"
complete -c ilmek -n "__fish_seen_subcommand_from setup" -l diff -d "Diff against binary defaults"
complete -c ilmek -n "__fish_seen_subcommand_from setup" -l tool -r -d "Interactive diff tool"
complete -c ilmek -n "__fish_seen_subcommand_from setup" -l to -xa "(__fish_complete_directories)" -d "Export fresh defaults to directory"
complete -c ilmek -n "__fish_seen_subcommand_from setup; and __fish_contains_opt diff tool to" -a "core templates"

# init
complete -c ilmek -n "__fish_seen_subcommand_from init" -l project -xa "(__fish_complete_directories)" -d "Target project directory"
complete -c ilmek -n "__fish_seen_subcommand_from init" -s t -l template -xa "(ilmek __complete templates 2>/dev/null)" -d "Template name"
complete -c ilmek -n "__fish_seen_subcommand_from init" -l list -d "List available templates and languages"
complete -c ilmek -n "__fish_seen_subcommand_from init" -l diff -d "Diff project against template"
complete -c ilmek -n "__fish_seen_subcommand_from init" -l tool -r -d "Interactive diff tool"
complete -c ilmek -n "__fish_seen_subcommand_from init" -l to -xa "(__fish_complete_directories)" -d "Export rendered template to directory"
complete -c ilmek -n "__fish_seen_subcommand_from init; and not __fish_contains_opt list; and not string match -qr '^-' -- (commandline -ct)" -a "(ilmek __complete langs (__ilmek_init_template) 2>/dev/null)"

# sync, up, down, doctor, status
complete -c ilmek -n "__fish_seen_subcommand_from sync up down doctor status" -l project -xa "(__fish_complete_directories)" -d "Project directory"
complete -c ilmek -n "__fish_seen_subcommand_from status" -s a -l all -d "Include universal routes"
complete -c ilmek -n "__fish_seen_subcommand_from status" -l json -d "Output status as JSON"

# help
complete -c ilmek -n "__fish_seen_subcommand_from help; and test (count (commandline -opc)) -eq 2" -a "__TOPICS_SPACE__"

# completion
complete -c ilmek -n "__fish_seen_subcommand_from completion; and test (count (commandline -opc)) -eq 2" -a "bash zsh fish powershell"

# run
complete -c ilmek -n "__fish_seen_subcommand_from run" -xa "(__fish_complete_subcommand --fcs-skip=2)"

# broker
complete -c ilmek -n "__fish_seen_subcommand_from broker" -l socket -r -d "Unix socket path"
complete -c ilmek -n "__fish_seen_subcommand_from broker" -l engine -xa "podman docker" -d "OCI engine"
`

const powershellCompletionScript = `# PowerShell completion for ilmek
# Install: add to your $PROFILE:
#   ilmek completion powershell | Out-String | Invoke-Expression

Register-ArgumentCompleter -Native -CommandName @('ilmek', 'ilmek.exe') -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)

    $tokens = @()
    foreach ($el in $commandAst.CommandElements) {
        if ($el.Extent.StartOffset -lt $cursorPosition) {
            $tokens += $el.Extent.Text
        }
    }
    $completeEmpty = ($wordToComplete -eq '')
    $argCount = $tokens.Count
    if (-not $completeEmpty) {
        $argCount -= 1
    }

    $makeResult = {
        param($text, $tip)
        if (-not $tip) { $tip = $text }
        [System.Management.Automation.CompletionResult]::new($text, $text, 'ParameterValue', $tip)
    }

    $commands = [ordered]@{
        'setup'      = 'Bootstrap config dir, default config, templates and shims'
        'init'       = 'Initialize a project from a template and sync shims'
        'sync'       = 'Create missing shims for declared LSPs'
        'up'         = 'Start the universal container for a project'
        'down'       = 'Stop the universal container for a project'
        'status'     = 'Show universal container and project routes'
        'doctor'     = 'Check engine, compose, config, shims, and containers'
        'run'        = 'Exec command with shims first on PATH'
        'clean'      = 'Remove cached out-of-project files'
        'broker'     = 'Run the host-side Unix socket broker for sandboxed editors'
        'version'    = 'Print build version'
        'format-lsp' = 'Run the formatter language server'
        'completion' = 'Print shell completion script'
        'help'       = 'Show usage or read an embedded doc topic'
    }

    if ($argCount -le 1) {
        $commands.Keys | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
            & $makeResult $_ $commands[$_]
        }
        return
    }

    $exe = $tokens[0]
    $cmd = $tokens[1]
    $prev = ''
    if ($completeEmpty) {
        $prev = $tokens[$tokens.Count - 1]
    } elseif ($tokens.Count -ge 2) {
        $prev = $tokens[$tokens.Count - 2]
    }

    switch ($cmd) {
        'setup' {
            if ($prev -eq '--engine') {
                @('podman', 'docker') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'OCI engine' }
                return
            }
            if ($prev -eq '--to' -or $prev -eq '--tool') {
                return
            }
            if ($wordToComplete -like '-*') {
                @('--engine', '--diff', '--tool', '--to') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ $_ }
            } elseif ($tokens -contains '--diff' -or $tokens -contains '--tool' -or $tokens -contains '--to' -or ($tokens | Where-Object { $_ -like '--tool=*' -or $_ -like '--to=*' })) {
                @('core', 'templates') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Setup scope' }
            }
        }
        'init' {
            if ($prev -eq '-t' -or $prev -eq '--template') {
                (& $exe __complete templates 2>$null) | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Template' }
                return
            }
            if ($prev -eq '--project' -or $prev -eq '--to' -or $prev -eq '--tool') {
                return
            }
            if ($wordToComplete -like '-*') {
                @('--project', '-t', '--template', '--list', '--diff', '--tool', '--to') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ $_ }
                return
            }
            $tmpl = ''
            for ($i = 2; $i -lt $argCount; $i++) {
                if (($tokens[$i] -eq '-t' -or $tokens[$i] -eq '--template') -and ($i + 1 -lt $argCount)) {
                    $tmpl = $tokens[$i + 1].Trim('"', "'")
                } elseif ($tokens[$i] -like '--template=*') {
                    $tmpl = $tokens[$i].Substring('--template='.Length).Trim('"', "'")
                } elseif ($tokens[$i] -like '-t=*') {
                    $tmpl = $tokens[$i].Substring('-t='.Length).Trim('"', "'")
                }
            }
            (& $exe __complete langs $tmpl 2>$null) | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Language preset' }
        }
        { $_ -in 'sync', 'up', 'down', 'doctor' } {
            if ($prev -ne '--project' -and $wordToComplete -like '-*') {
                @('--project') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Project directory' }
            }
        }
        'status' {
            if ($prev -ne '--project' -and $wordToComplete -like '-*') {
                @('--project', '-a', '--all', '--json') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ $_ }
            }
        }
        'run' {
            if ($argCount -eq 2) {
                Get-Command -Name "$wordToComplete*" -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Name -Unique | ForEach-Object { & $makeResult $_ 'Command' }
            }
        }
        'help' {
            if ($argCount -eq 2) {
                @(__TOPICS_PS__) | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Help topic' }
            }
        }
        'completion' {
            if ($argCount -eq 2) {
                @('bash', 'zsh', 'fish', 'powershell') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'Shell' }
            }
        }
        'broker' {
            if ($prev -eq '--engine') {
                @('podman', 'docker') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ 'OCI engine' }
                return
            }
            if ($prev -eq '--socket') {
                return
            }
            if ($wordToComplete -like '-*') {
                @('--socket', '--engine') | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object { & $makeResult $_ $_ }
            }
        }
    }
}
`
