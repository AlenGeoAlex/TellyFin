package chat

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CommandTimeout bounds one command, including sending its answer.
const CommandTimeout = 2 * time.Minute

// Router turns messages you type into command runs and sends back their answers.
// Only messages starting with "/" are commands; everything else is left alone.
type Router struct {
	send     Messenger
	log      *slog.Logger
	commands []Command
}

func NewRouter(send Messenger, log *slog.Logger) *Router {
	return &Router{send: send, log: log.With("component", "chat")}
}

// Add registers commands. Call it before the first message arrives.
func (r *Router) Add(cmds ...Command) { r.commands = append(r.commands, cmds...) }

// Handle runs the command in a message and replies to it. It returns at once; the command
// runs on its own goroutine so slow commands never hold up incoming updates.
func (r *Router) Handle(ctx context.Context, msg Message, text string) {
	args, ok := Args(text)
	if !ok {
		return
	}
	// The update that carried the message may be done before the command is; give the
	// command its own deadline instead.
	go r.run(WithMessage(context.WithoutCancel(ctx), msg), msg, args)
}

func (r *Router) run(ctx context.Context, msg Message, args []string) {
	ctx, cancel := context.WithTimeout(ctx, CommandTimeout)
	defer cancel()

	var out bytes.Buffer
	root := r.tree()
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.ExecuteContext(ctx)

	answer := strings.TrimSpace(out.String())
	if err != nil {
		r.log.Warn("command failed", "command", args[0], "err", err)
		answer = strings.TrimSpace("⚠️ " + err.Error() + "\n\n" + answer)
	}
	if answer == "" {
		return // the command answered in its own way, e.g. /get's status messages
	}
	if _, err := r.send.Send(ctx, SavedMessages, answer, msg.ID); err != nil {
		r.log.Error("send reply", "command", args[0], "err", err)
	}
}

// tree builds a fresh command tree for one message.
func (r *Router) tree() *cobra.Command {
	root := &cobra.Command{
		Use:               "tellyfin",
		Short:             "TellyFin commands",
		SilenceErrors:     true, // the router shows the error
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			cmd.SilenceUsage = true // past argument checks, a failure is not a usage mistake
		},
	}
	root.SetHelpCommand(&cobra.Command{
		Use:     "help [command]",
		Aliases: []string{"start"},
		Short:   "List the commands, or explain one",
		Run: func(cmd *cobra.Command, args []string) {
			target, _, err := root.Find(args)
			if err != nil || target == nil {
				target = root
			}
			cmd.Print(Help(target))
		},
	})
	root.SetUsageFunc(func(cmd *cobra.Command) error { cmd.Print(Help(cmd)); return nil })
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) { cmd.Print(Help(cmd)) })
	for _, c := range r.commands {
		root.AddCommand(c())
	}
	return root
}

// Args reads "/command arg arg" into cobra arguments. The command is lower-cased and a
// "@name" suffix ("/search@bot") is dropped. Arguments are split on spaces only, so an
// apostrophe in a title ("ocean's") is just a letter.
func Args(text string) ([]string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") || len(fields[0]) < 2 {
		return nil, false
	}
	name, _, _ := strings.Cut(strings.ToLower(fields[0][1:]), "@")
	return append([]string{name}, fields[1:]...), true
}

// Help writes cobra's command information the way a chat reads it: slash commands,
// one line each, no CLI flags section unless the command has flags of its own.
func Help(cmd *cobra.Command) string {
	var b strings.Builder
	if !cmd.HasParent() {
		b.WriteString("TellyFin commands:\n")
	} else {
		fmt.Fprintf(&b, "%s\n", usageLine(cmd))
		if cmd.Long != "" {
			b.WriteString("\n" + strings.TrimSpace(cmd.Long) + "\n")
		} else if cmd.Short != "" {
			b.WriteString(cmd.Short + "\n")
		}
	}
	for _, sub := range cmd.Commands() {
		if sub.IsAvailableCommand() || sub.Name() == "help" { // cobra hides help; a chat should list it
			fmt.Fprintf(&b, "• %s: %s\n", usageLine(sub), sub.Short)
		}
	}
	if cmd.Example != "" {
		b.WriteString("\nExamples:\n" + cmd.Example + "\n")
	}
	var opts pflag.FlagSet // -h/--help is noise in a chat
	cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Name != "help" {
			opts.AddFlag(f)
		}
	})
	if opts.HasAvailableFlags() {
		b.WriteString("\nOptions:\n" + opts.FlagUsages())
	}
	return b.String()
}

// usageLine is the command as you type it: "/index add <@channel>".
func usageLine(cmd *cobra.Command) string {
	path := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
	rest := strings.TrimPrefix(cmd.Use, cmd.Name())
	return "/" + path + rest
}
