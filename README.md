# Try It Later

[![The replay: the agent tries Pong Wars, 1,064 days after I starred it, and then the game runs on the page](replay.gif)](https://try-it-later-b7syy.sprites.app)

I have starred more than 860 GitHub repos and tried almost none of them. This agent tries them for me.

Every night it picks old stars, gets them running on a clean [Fly.io Sprite](https://fly.io/sprites), works around whatever breaks the build, and stops when one works. In the morning there is something live to keep or discard. Nothing was installed on my laptop.

Somebody already built these things. They only needed someone to try them.

**[Watch the replay](https://try-it-later-b7syy.sprites.app)**, no sign-in needed. The Sprite may be asleep, so the first page can take a few seconds.

**Built for [Hack-mas 2026](https://fly.io/hackmas/)**, on Fly.io Sprites with the GitHub, Box, Pinecone and Deepgram connectors. It is young, and it shows. The first run stopped at an app whose only page asked for a GitHub registration, and called that a success. The second ended after a minute, because my Claude plan had reached its limit. So the agent now knows that such a page doesn't count, and it runs on Claude Haiku, the smallest model.

Since then the timer has done its job. On 30 December, 31 December and 1 January it started at 01:00, and by 01:08 something worked: an [OpenCode plugin](https://github.com/NoeFabris/opencode-antigravity-auth), a docs site and the [site of an Instagram feed API](https://github.com/scribo-dev/instagram-feed-api). In the last one, the agent was shown what had fixed four earlier repos. The replay plays that run.

## How it works

Two kinds of Sprite, and only one of them is trusted.

| | Control plane | Bench |
|---|---|---|
| How many | One | One per star, forked from a clean base |
| Runs | The dashboard, the timer, Claude Code | A stranger's code |
| Holds | The connectors, the Claude login, a token that only works on `bench-` Sprites | Nothing worth stealing |

1. **A timer wakes the control plane** at 01:00. Stars are read through the GitHub connector, so there is no GitHub key on the Sprite. Private repos are dropped before anything is stored. A button on the dashboard reads the stars again at any other time.
2. **Code picks a star** from those with files that could run: a web app, a command line tool or a library. It picks at random, unless I asked for something. I can type "a small game for the browser", or say it: Deepgram writes it down, in English or Indonesian, and Pinecone finds the closest repos I haven't tried. The wish stays until one of them works. Lists, courses, plugins, phone apps and whatever needs a graphics card are left out.
3. **Claude Code gets it running**, with the Haiku model. Its own tools are switched off. All it can do is run a command on that star's Bench, and say why. It has 40 commands and 25 minutes.
4. **Code decides if it works**, not the model. It opens the public address, looks at the page in a real browser, puts the Sprite to sleep, wakes it, and looks again. A blank page, an error or an endless "Loading" doesn't count.
5. **If it works, the night is over** and the Sprite sleeps until I open it. Deepgram reads the agent's review aloud, so I can listen to it over coffee. If not, that Sprite is destroyed and the next star gets its turn, up to five.
6. **If I keep it, a backup goes to Box**: the source as it was, a setup script, a start script, the screenshot and a card with a hash of each. **Then the backup is tested**: code restores it on another Sprite, checks the app there, and destroys that Sprite again. The page says how long that took, or why it failed. After that I can archive the app, which destroys its own Sprite. What I saved in the app goes to Box first, and nothing is destroyed until the whole backup has been read back. One click restores it all on a new Sprite, by code alone, and checks it as strictly as the first time.
7. **What fixed one repo is offered to the next.** Up to three repairs from each repo that ran, even if only up to its sign-in page, are kept in Pinecone. When a later repo prints a similar error, code shows the agent what helped then. Pinecone also finds a repo by what it's about, from its description, topics and README, for visitors too: "something to share files".

Every failure is counted on the dashboard too.

**The replay** is where a visitor lands. It plays back a few real runs, sped up, with the failures among them. An app that I opened to visitors can be used right there. It ends with a box for your own GitHub username.

**What there is to open** depends on what the repo is. The agent decides that after reading it.

| | What I open | What code checks first |
|---|---|---|
| Web app | The app | |
| Command line tool | A terminal in the browser, with the first example already run and others to copy | The first example ends without an error and prints something. A tool that fills the screen has to stay open |
| Library | One example from its docs that I can edit and run, next to what it gives | The example ends without an error, and prints something or makes a file |
| Library that draws on web pages | Its own examples, or a small page the agent made with it | |

For all four, code opens the page before and after a sleep. The terminal and the code page are for me only, since anyone who opens them can run anything on that Sprite. They hold no secrets, but their address is only hard to guess, not locked.

**Not only my stars.** On the dashboard, anyone can type a GitHub username and see what that person starred, which of those the agent could try, and the three oldest of them. Visitors only look. Signed in, I can also have the agent try one of them, even one that the code would skip, since it only guesses from the names of files. It takes about 30 requests to GitHub for 1,000 stars, which is the most it reads. GitHub allows thousands an hour, but the nights need some too, so there are at most 60 lookups an hour and an answer is kept for a day.

## Run your own

You need Go, flyctl, a Sprites 2 organization, and two Sprites: `try-it-later`, with Claude Code signed in and allowed to use your GitHub, Box, Pinecone and Deepgram connectors, and `bench-base`, a clean one with Docker, Node and a headless browser, saved as checkpoint `v1`.

Pinecone needs an index called `try-it-later` that makes its own embeddings, with the model `llama-text-embed-v2` and the field `text`. Without Box there are no backups, without Pinecone nothing is learned, and without Deepgram the browser's own voice reads the reviews. The rest works.

```bash
./deploy.sh YOUR_ORG          # build, copy, make the token, set the timer
./set-password.sh YOUR_ORG    # without a password, everyone can only look
```

On your own computer:

```bash
go test ./...
GITHUB_TOKEN=$(gh auth token) go run . stars    # how many of your stars could run
go run . serve                                  # the dashboard, on localhost:8080
```

## What it can't do

- "Works" means that the page opens and shows something. It doesn't mean that every button does.
- A tested backup means that the app opens again from it. What I save in the app later is only packed when I archive it.
- A wish finds what is close in meaning, which isn't always what I meant. The page shows the first three before the night starts. English works better, since most READMEs are in English.
- A tool that passes has done one example. A library's example was picked by the agent, not by its authors.
- A night skips phone and desktop apps, repos over 100 MB, and whatever needs a graphics card. I can still ask for one by hand, but it will rarely work.
- Nothing that needs a real account or API key. It says so and moves on.
- Archiving saves the files an app writes in its home folder, up to 16 MB. A separate database such as PostgreSQL, anything in Docker, or a file elsewhere isn't copied. Then it stops and says so, unless I tick a box.
- A Bench can reach GitHub and package registries, because the apps need them. That is why it holds nothing worth stealing.

## Licence

[MIT](LICENSE). The colours, buttons and badges come from [gr8r-studio](https://github.com/gr8rstudio/gr8r-studio), also MIT. The terminal is [ttyd](https://github.com/tsl0922/ttyd), MIT too. The apps belong to their authors, and every star links to its repo.
