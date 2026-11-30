## Memory: `smooth`

`smooth` keeps what agents verified as markdown facts, per directory plus one global memory: a
directory reads its own memory, its ancestors' and the global one. Read facts through it, never
the files whole. Its MCP tools, where loaded, are the same commands; `smooth` missing is a loud
failure, not a reason to skip the memory.

**Before a task**, search with two or three of the task's own identifiers, and say in your first
message what you searched and what came back:

    smooth find <term> <term> [-p <project>]   # ranked facts, one line each: ~ lacks a term, * standing note, ! corrected later
    smooth show <id> [<id>…]                   # one whole fact, and the later facts that cite or correct it
    smooth notes [<project> [<file>]]          # standing notes: the projects, a project's files, a file's rules

A hit is a lead, not the truth: run its Evidence recheck before acting on it. Search again before
reporting anything absent, and retry a miss with the other word for the thing.

**After a task**, save what you verified. `smooth new` is the whole save: never a file written by
hand, nothing recorded anywhere else.

    smooth new [-p <project>] <topic> <task> -   # the entry on stdin; prints the path it made
    smooth new -g <topic> <task> -               # what holds everywhere: the global memory
    smooth new … - -a <file> [-a <folder>]       # assets, copied beside the entry; show lists them

In a tree with no memory, the first save makes one at its git root. Anything binary, a raw dump
or a file over about 50 KB is an asset, never part of the entry. An entry has one `## `
heading per fact, a sentence that names its key identifier, then **Trap**, **Evidence**
(repo@commit or version, the lines or the command and its output, and a recheck that works in a
fresh clone) and **Apply**. A later task of the session passes the printed
`<unix-timestamp>-<topic>` as its topic. A fact that no longer holds gets a new one headed
"Correction to" with the old file and id; an entry is never edited. Never a token, key, cookie or
env file's contents. A task that taught nothing writes nothing.

**Moving, backing up or restoring** a memory is the only time the store is handled by hand. The
store is `$SMOOTH_HOME`, else `$XDG_DATA_HOME/smooth`, else `~/.local/share/smooth`, keyed by paths
relative to `~`, so a whole copy serves another machine. An entry file's modification time is its
fact's date, and a correction shows under the fact it corrects only when its file is newer than
that fact's session stamp; folder times are never read. Keep file times, and move a memory whole:
the path inside it is part of every id, and corrections reach only their own memory.

    mv <old key> <new key>                       # what smooth dirs prints for a moved directory: mkdir -p the parent, never the key
    rsync -a <store>/ <copy>/                    # a copy, a backup or another machine; cp -a keeps times too, cp, scp without -p and git do not
    tar -C <store> -cf <file>.tar .              # an archive, kept outside the store; tar -C <store> -xf <file>.tar restores it
    tar -C <store> -df <file>.tar && echo same   # every archived file is back with its content and time

A symlinked `_memory` or `global` is copied as the link: copy what it points at too. Lost times
come back only from a copy that kept them: touching a file to its session stamp drops a late
correction from under the fact it corrects.
