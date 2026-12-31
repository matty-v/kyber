package agent_base_test

// Pane captures of Claude Code permission prompts for kyber-screen-prompt
// (MAT-272: one of these stood on an operator's agent with nothing to act on
// in the console).
//
// REAL captures, byte for byte: tmux capture-pane -p -J -S -40 on a real
// agent, Claude Code 2.1.353, 2026-12-31. (The script captures without -J;
// the harness draws every row itself, so -J changes trailing spaces only.)
// Do not reflow or trim them.

// REAL: a Bash command's permission prompt in a 100x40 pane.
const ccRealPermBash100 = `

───────────────────────────────────────────────

 ▐▛███▛█   Claude Code v2.1.353
▝▜██████▀  Haiku 5.5 · Claude Ultra
 ▝▝   ▝▝   /tmp/permproj

  ✉ You've got mail · a letter from the Claude Code team · /letter to open

❯ Run this exact shell command with the Bash tool and nothing else: touch /tmp/permproj/a.txt       

● Calling kyber-request-reply, running 1 shell command…
  ⎿  $ touch /tmp/permproj/a.txt














────────────────────────────────────────────────────────────────────────────────────────────────────
 Bash command
 Create empty file a.txt in permproj

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 touch /tmp/permproj/a.txt
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to proceed?
 ❯ 1. Yes                                                
   2. Yes, and always allow access to /tmp/permproj from this project                             
   3. Yes, and switch to auto mode · auto mode handles these prompts for you                        
   4. No                                                                                     

 tab to amend · ctrl+x r to report unwanted prompt · esc to cancel
`

// REAL: the same prompt, the same moment, with the window resized to 47x32 (a phone's
// terminal). The footer has one hint fewer and the labels are wrapped.
const ccRealPermBash47 = `

───────────────────────────────────────────────
▝▜██████▀  Haiku 5.5 · Claude Ultra
 ▝▝   ▝▝   /tmp/permproj

  ✉ You've got mail · a letter from the Claude
  Code team ·
  /letter to open

❯ Run this exact shell command with the Bash   
  tool and nothing else: touch                 
  /tmp/permproj/a.txt                          

  Calling kyber-request-reply, running 1 shell
  command…
  ⎿  $ touch /tmp/permproj/a.txt

───────────────────────────────────────────────
 Bash command
 Create empty file a.txt in permproj

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 touch /tmp/permproj/a.txt
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and always allow access to
      /tmp/permproj from this project
   3. Yes, and switch to auto mode · auto mode
      handles these prompts for you
   4. No

 tab to amend · esc to cancel
`

// REAL: the same prompt again at 42x13. The harness clips the top of the prompt away
// and says so above the footer ("↑ 4 more lines"); no rule opens it any more.
const ccRealPermBash42x13 = `

──────────────────────────────────────────
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 touch /tmp/permproj/a.txt
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and always allow access to
      /tmp/permproj from this project
   3. Yes, and switch to auto mode · auto
      mode handles these prompts for you
   4. No
 ↑ 4 more lines
 tab to amend · esc to cancel
`

// REAL: an MCP tool's permission prompt in a 100x40 pane.
const ccRealPermMCP100 = `

───────────────────────────────────────────────

 ▐▛███▛█   Claude Code v2.1.353
▝▜██████▀  Haiku 5.5 · Claude Ultra
 ▝▝   ▝▝   /tmp/permproj

  ✉ You've got mail · a letter from the Claude Code team · /letter to open

❯ Run this exact shell command with the Bash tool and nothing else: touch /tmp/permproj/a.txt       

  Calling kyber-request-reply, running 1 shell command…
  ⎿  $ touch /tmp/permproj/a.txt












────────────────────────────────────────────────────────────────────────────────────────────────────
 Tool use
 kyber-request-reply — Set Goal Tool: (MCP)
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 summary: "Create empty file /tmp/permproj/a.txt via touch"
 accepted_at: "2026-12-31T23:17:49.232097Z" (Dec 31, 2026, 4:17 PM MST)
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 About the kyber-request-reply — Set Goal Tool:
 │ Refine this agent's current goal after understanding the accepted prompt. Use the
 │ accepted_at revision returned by the prompt instruction or get_goal.

 Do you want to proceed?                              
 ❯ 1. Yes                                                                                         
   2. Yes, and don't ask again for kyber-request-reply — Set Goal commands in /tmp/permproj         
   3. No                                                                                     

 tab to amend · ctrl+x r to report unwanted prompt · esc to cancel
`

// REAL: an MCP tool's permission prompt at 47x32 (a later call of the same tool). Its
// second option is worded differently from the 100-column one: the harness
// rewords by width.
const ccRealPermMCP47 = `

───────────────────────────────────────────────
❯ Use the Write tool to create the file        
  /tmp/permproj/b.txt containing the single    
  line: hello                                  

  Calling kyber-request-reply…

● Write(b.txt)

───────────────────────────────────────────────
 Tool use
 kyber-request-reply — Set Goal Tool: (MCP)
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 summary:
   │ Write file /tmp/permproj/b.txt
   │ containing the single line hello
 accepted_at:
   │ 2026-12-31T23:21:18.703877Z
   (Dec 31, 2026, 4:21 PM MST)
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 About the kyber-request-reply — Set Goal Too…
 │ Refine this agent's current goal after
 │ understanding the accepted prompt. Use…
 (ctrl+o to expand description)

 │ This tool: kyber-request-reply — Set Goal
 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and don't ask again for this tool
      in this project
   3. No

 tab to amend · esc to cancel
`

// REAL: a file write's permission prompt at 47x32. Its question names the file.
const ccRealPermCreate47 = `

───────────────────────────────────────────────
  tool and nothing else: touch                 
  /tmp/permproj/a.txt                          

  Called kyber-request-reply, did not run 1   
  other call                  
  ⎿  $ touch /tmp/permproj/a.txt
  ⎿  Interrupted · What should Claude do inste…

❯ Use the Write tool to create the file        
  /tmp/permproj/b.txt containing the single    
  line: hello                                  

  Called kyber-request-reply

● Write(b.txt)                                 

───────────────────────────────────────────────
 Create file                                   
 b.txt                                         

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
  1 hello
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to create b.txt?               
 ❯ 1. Yes                                  
   2. Yes, and switch to accept edits        
      (auto-approve file edits and common file
      commands) for this session (shift+tab)   
   3. No

 tab to amend · esc to cancel        
`

// REAL: the plan-approval prompt (plan mode) in a 100x40 pane. A "▔" rule opens it, a rule
// stands between the plan and the question, the footer is one hint, and the
// last row takes typed text.
const ccRealPlan100 = `

───────────────────────────────────────────────

  ⎿  /plan to preview          
▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔
   Ready to code?       
   Here is Claude's plan:

  ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
   Plan: create c.txt                                                                               

   Context: The user wants a file c.txt containing hi in /tmp/permproj.

   1. Use the Write tool to create /tmp/permproj/c.txt with the single line hi.
   2. Verify by reading the file back with the Read tool.
  ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌  

















  ────────────────────────────────────────────────────────────────────────────────────────────────
   Would you like to proceed?                         

   ❯ 1. Yes, and use auto mode                                                                    
     2. Yes, manually approve edits                                                                 
     3. Tell Claude what to change                                                                  
        shift+tab to approve with this feedback       

   esc to cancel                                        
`

// REAL: a file write's permission prompt at 47x32 in a session that has a title: a
// rule carrying the title closes the prompt, under the footer.
const ccRealPermCreateTitled47 = `

───────────────────────────────────────────────
     -line-plan-bubbly-leaf-of-890ea6f3-a46d-4d
     c8-9a58-f0b06ff200d9.md · /plan to edit
     Plan: create c.txt

     Context: The user wants a file c.txt
     containing hi in /tmp/permproj.

     1. Use the Write tool to create
        /tmp/permproj/c.txt with the single
        line hi.
     2. Verify by reading the file back with
        the Read tool.

● Write(c.txt)

───────────────────────────────────────────────
 Create file
 c.txt

╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
  1 hi
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌

 Do you want to create c.txt?
 ❯ 1. Yes
   2. Yes, and switch to accept edits
      (auto-approve file edits and common file
      commands) for this session (shift+tab)
   3. No

 tab to amend · esc to cancel
─────────────────────────── create-c-txt-file ─
`

// TRANSCRIBED from the operator's screenshot of 2026-12-31 (not a capture):
// the prompt that was missed, in a 47-column pane. A timed request with a
// countdown, a long command clipped above ("↑ 243 more lines"), two options.
// The line wraps are the screenshot's; the rows above the dashed rule are the
// last of the command.
const ccTranscribedTimedPermission = `│ await b.close();
│ EOF
│ node shot2.mjs && node shot.mjs
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 │ Claude Code can't be sure it read this command
 │ the way the shell will, so it can't rule out
 │ a dangerous removal. Read the command, and
 │ don't go ahead if you can't tell what it does.
 ⚠ Claude Code will automatically block this
 request in 0:46, to avoid holding up an
 unattended session


 Do you want to proceed?
 ❯ 1. Yes
   2. No
 ↑ 243 more lines
 tab to amend · esc to cancel
`
