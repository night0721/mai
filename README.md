# mai
mai (My AI) is an MCP server that gives coding agents like Claude Code and Codex the code of all of your projects, not only the one they are working in.

An agent only sees the project it was started in. Ask it "how did I make a layer surface in Wayland before?" and it can't know which of your projects did, so it greps your home and reads whatever matches. With mai it gets the code, with its file and lines, in one call:
```
search "wayland layer shell surface"
~/.nky/git/air/air.c:398-425 static void wayland_init(void)
~/.nky/git/air/air.c:393-396 static const struct zwlr_layer_surface_v1_listener layer_surface_listener =
```

What that saves, measured on 36 of my projects (669k tokens of code):
| To | Without mai | With mai |
|---|---|---|
| Find a function by what it does | grep for any of the words gives 289 files and 2,800 lines (median); for all of them misses it 18 times in 39 | The right one in the top 3 for 35 of 39 questions, in about 700 tokens |
| See what is in a project | Read it: 12,600 tokens for ccc | Its outline: 1,000 tokens |
| Find code copied between projects | Read all 669k tokens and compare | 46 groups in a second, 1,800 tokens |
| Know you wrote it before | Remember it | Told right after writing it |

The last two are how copies drift apart. mai found that vip's `replace_home` writes into the string it reads from, a bug that the newer copy in ccc fixed and vip never got. It finds both, says which changed last, and tells the agent the moment it writes a third.

# Features
**Search**
- Keyword search with SQLite FTS5 that matches inside names too, so `battery` finds `getBattery`, and other forms of a word, so `gitignored` finds `gitignore`
- Code with the most words of the query comes first, where rare words and words in a function or type name count more, then the best by BM25
- Naming a file puts its code first, like `bbb.c`, and naming a project helps, like `bbb battery`
- Limit a search to one project or directory
- The best 3 results come with their code and the rest as one line each, so the agent reads only what it needs

**Outlines**
- Every function and type of a file or project with its lines, about a tenth of the size of the code

**Copies**
- Finds code you copied between projects, also when it was renamed or edited since, and tells which copy changed last, so you see the copies that drifted apart, like a fix that only one of them has
- Tells Claude Code right after it writes a function that you have one like it in another project, so it can match the better copy or tell you that yours fixes a bug the others still have. Once a function a session, in about half a second

**Index**
- One local index for all of your projects, stored in `~/.local/share/mai/mai.db`
- Splits C, Go, Python, JavaScript, TypeScript, Java, Kotlin, Rust, Lua and shell into functions, methods, classes and types with tree-sitter, with the comments and Rust attributes above them. In C also macros and globals like `keys[]` in a `config.h`. Code outside of functions, like the commands of a shell script, is kept in blocks of up to 60 lines
- Follows `.gitignore`, so dependencies like a virtualenv and build output stay out. Files over 5000 lines are skipped too, as they are nearly always vendored or generated, like `stb_image.h` or `glad.c`
- Before each search, indexes again what changed under the folders you indexed, and forgets deleted files, so results and line numbers are never out of date. That adds about a tenth of a second
- Tells the agent which projects you have when it starts, with their languages and the first line of their README, so it knows what to look for. That is about 25 tokens a project
- Nothing to run besides mai, and nothing leaves your machine except the results the agent asks for

# Usage
```sh
mai index <path>   # Index a project, or a folder of projects
mai watch <path>   # Re-index files under <path> as soon as they change
mai search <query> # Search from the terminal
mai outline <path> # Outline a file or folder from the terminal
mai dupes [path]   # List code that is in more than one project, or that has a copy under <path>
mai status         # Check that the indexes are in sync
mai projects       # Show what mai tells the agent about your projects
mai serve          # Run the MCP server on stdin and stdout
mai hook           # Run as a Claude Code hook after a file is written or edited
```

Index your projects once, then add mai to your agent. New projects in a folder you indexed are found by themselves:
```sh
mai index ~/.nky/git
claude mcp add --scope user mai -- mai serve # Claude Code
codex mcp add mai -- mai serve               # Codex
```

The agent gets three tools:
| Tool | Argument | Meaning |
|---|---|---|
| `search` | `query` | Words the code would contain, like names of functions, types or files |
| | `path` | Only search under this directory (optional) |
| | `limit` | How many results, 10 by default (optional) |
| | `full` | Give the code of every result, not only of the best 3 (optional) |
| `outline` | `path` | A file, or a folder like a project |
| `dupes` | `path` | Only code with a copy under this folder (optional) |
| | `min` | How alike in percent, 60 by default and 15 less for the same name. 100 for exact copies (optional) |
| | `same_project` | Also copies inside one project (optional) |
| | `limit` | How many groups, 20 by default (optional) |

The best 3 search results are whole functions or types with their file and lines, like `/home/night/.nky/git/bbb/bbb.c:120-158`, cut at 80 lines. The others are one line with their signature, for the agent to read if it needs them, so a search is about 700 tokens.

An outline has a line for each function, type and block of top-level code, like `236-248 void replace_home(char *str)`. A folder's outline leaves out the top-level code and stops at 400 lines. A file or folder that isn't indexed yet is indexed first, and the folder is kept up to date like the ones you indexed.

Dupes compares every function and type with every other by the pairs of tokens they share, without comments, so a renamed or edited copy still counts. Two with the same name need less, as a copy usually keeps its name. Each group has its copies newest first by when `git blame` says their lines changed:
```
8. replace_home: 3 copies, 51-56% alike, 24 lines would go
   ~/.nky/git/zsm/src/lib/util.c:49-64 char *replace_home(char *str) (2025-05-29)
   ~/.nky/git/ccc/ccc.c:236-248 void replace_home(char *str) (2024-11-21)
   ~/.nky/git/vip/vip.c:729-739 void replace_home(char *path) (2024-11-12)
```

To be told about copies as Claude Code writes code, add the hook to `~/.claude/settings.json`:
```json
{
  "hooks": {
    "PostToolUse": [
      {
        "matcher": "Write|Edit|MultiEdit",
        "hooks": [{ "type": "command", "command": "mai hook 2>/dev/null || true" }]
      }
    ]
  }
}
```
It looks only at the functions that were written or changed, and finds the ones at least 60% alike in other projects, or 45% with the same name. Claude then sees:
```
mai: the user already has code like what you just wrote, in their other projects.
- int readch(void) (~/.nky/git/vip/vip.c:508-561) is like:
  ~/.nky/git/ccc/ccc.c:1535-1588 int readch(void), 100% alike, changed 2024-11-17
```
A file in a folder you indexed is indexed again; any other file, like one in `/tmp`, is only compared and not kept. When it finds nothing, or anything goes wrong, it says nothing.

# Configuration
- `MAI_DB` sets where the index is kept, `$XDG_DATA_HOME/mai/mai.db` by default (`~/.local/share/mai/mai.db`).

# Dependencies
- go (to build)
- gcc (for sqlite and tree-sitter)
- git (to follow `.gitignore`)

# Building
You will need to run these with elevated privileges.
```
$ go build -tags sqlite_fts5
# install -Dm755 mai /usr/local/bin/mai
```

# Not supported
- Other languages, like Zig, Ruby and C#, are skipped. C++ is read with the C grammar
- Search by meaning: a query only finds code that contains its words, so `random` doesn't find `frand`. Words shorter than 3 characters are ignored

# Contributions
Contributions are welcomed, feel free to open a pull request.

# License
This project is licensed under the GNU Public License v3.0. See [LICENSE](https://github.com/night0721/mai/blob/master/LICENSE) for more information.
