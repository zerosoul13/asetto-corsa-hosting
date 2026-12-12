---------------------------- MODULE Lifecycle ----------------------------
(***************************************************************************)
(* Bounded model of internal/lifecycle: the transition table in machine.go *)
(* driven by operator commands and by the supervisor's process goroutines, *)
(* which post Launched/Ready/LaunchFailed/Exited for their own attempt, in  *)
(* order,                                                                  *)
(* onto one FIFO channel. A cancelled launch may still succeed, and any    *)
(* live process may exit on its own at any time.                           *)
(*                                                                         *)
(* Keep this table in step with machine.go: a change to one without the   *)
(* other is a review blocker.                                              *)
(*                                                                         *)
(* Section "Agent channel" adds what PR #103 put in front of the same      *)
(* supervisor: appd sends Start/Stop frames to hostd over one connection   *)
(* per VM, hostd runs them from a bounded queue through the same path as   *)
(* local commands, and appd shows what hostd last reported, or Unknown.    *)
(* Connections break, reconnect (newest wins), and go silent.              *)
(*                                                                         *)
(* ReplayOnReconnect = TRUE seeds a bug (appd resends commands after a     *)
(* reconnect) that the real code does not have; CommandAppliedAtMostOnce   *)
(* must then fail. Lifecycle.cfg keeps it FALSE; LifecycleReplayBug.cfg    *)
(* sets it TRUE and is expected to fail.                                   *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS
    MaxGen,            \* number of process attempts explored
    MaxSess,           \* number of agent connections explored
    MaxCmds,           \* number of command frames appd may mint
    QCap,              \* hostd's command queue capacity (commandQueue = 8)
    ReplayOnReconnect  \* seeded bug: appd resends commands on a new connection

Gens  == 1..MaxGen
Sess  == 1..MaxSess
Cmds  == 1..MaxCmds
Acts  == {"start", "stop"}
Live  == {"launching", "alive", "ready"}

VARIABLES
    state,      \* Machine.State
    gen,        \* Machine.Gen: the current attempt, 0 before the first
    proc,       \* proc[g]: the real process of attempt g
    killed,     \* attempts the supervisor has cancelled or terminated
    queue,      \* observations posted to the supervisor, oldest first
    unexpected  \* TRUE once an observation hit a pair missing from the table

VARIABLES
    obs,        \* history: attempts whose Ready the supervisor accepted in Starting
    nsess,      \* connections opened so far
    up,         \* up[s]: the transport of connection s is alive
    hs,         \* hostd's current connection, 0 if it is redialling
    as,         \* appd's current connection for this VM, 0 if none
    wire,       \* wire[s]: command frames appd wrote, not yet read by hostd
    hq,         \* hostd's command queue, drained by one executor goroutine
    sent,       \* last state hostd reported on its connection, "none" if none
    ups,        \* ups[s]: newest status frame hostd wrote that appd has not read
    vst,        \* appd's last status frame on its connection
    fresh,      \* appd saw a frame within StaleAfter
    nextCmd,    \* command ids minted so far
    cmdAct,     \* cmdAct[c]: the action of command c
    sentOn,     \* sentOn[c]: connection command c was last written to, 0 if none
    applied     \* applied[c]: times the supervisor handled command c (cap 2)

core  == <<state, gen, proc, killed, queue, unexpected>>
agent == <<nsess, up, hs, as, wire, hq, sent, ups, vst, fresh,
           nextCmd, cmdAct, sentOn, applied>>
vars  == <<core, obs, agent>>

NoFrame == [st |-> "none", g |-> 0]
Frames  == [st : {"Stopped", "Starting", "Running", "Stopping", "Failed"}, g : 0..MaxGen]
Cmd     == [id : Cmds, act : Acts]

TypeOK ==
    /\ state \in {"Stopped", "Starting", "Running", "Stopping", "Failed"}
    /\ gen \in 0..MaxGen
    /\ proc \in [Gens -> {"none", "launching", "alive", "ready", "dead"}]
    /\ killed \subseteq Gens
    /\ queue \in Seq([type : {"Launched", "Ready", "LaunchFailed", "Exited"}, gen : Gens])
    /\ unexpected \in BOOLEAN
    /\ obs \subseteq Gens
    /\ nsess \in 0..MaxSess
    /\ up \in [Sess -> BOOLEAN]
    /\ hs \in 0..MaxSess /\ as \in 0..MaxSess
    /\ wire \in [Sess -> Seq(Cmd)]
    /\ hq \in Seq(Cmd) /\ Len(hq) <= QCap
    /\ sent \in {"none", "Stopped", "Starting", "Running", "Stopping", "Failed"}
    /\ ups \in [Sess -> Frames \cup {NoFrame}]
    /\ vst \in Frames \cup {NoFrame}
    /\ fresh \in BOOLEAN
    /\ nextCmd \in 0..MaxCmds
    /\ cmdAct \in [Cmds -> Acts \cup {"none"}]
    /\ sentOn \in [Cmds -> 0..MaxSess]
    /\ applied \in [Cmds -> 0..2]

Init ==
    /\ state = "Stopped"
    /\ gen = 0
    /\ proc = [g \in Gens |-> "none"]
    /\ killed = {}
    /\ queue = <<>>
    /\ unexpected = FALSE
    /\ obs = {}
    /\ nsess = 0
    /\ up = [s \in Sess |-> FALSE]
    /\ hs = 0 /\ as = 0
    /\ wire = [s \in Sess |-> <<>>]
    /\ hq = <<>>
    /\ sent = "none"
    /\ ups = [s \in Sess |-> NoFrame]
    /\ vst = NoFrame
    /\ fresh = FALSE
    /\ nextCmd = 0
    /\ cmdAct = [c \in Cmds |-> "none"]
    /\ sentOn = [c \in Cmds |-> 0]
    /\ applied = [c \in Cmds |-> 0]

\* launchAttempt: Gen++, emit Launch{Gen}.
NewAttempt ==
    /\ gen < MaxGen
    /\ state' = "Starting"
    /\ gen' = gen + 1
    /\ proc' = [proc EXCEPT ![gen + 1] = "launching"]
    /\ UNCHANGED <<killed, queue, unexpected>>

\* ---- Operator commands. No-ops and rejections leave every variable as is,
\* ---- so they are stuttering steps and need no action of their own.

Start == state = "Stopped" /\ NewAttempt

Retry == state = "Failed" /\ NewAttempt

Stop ==
    \/ /\ state \in {"Starting", "Running"}   \* CancelLaunch / Terminate
       /\ state' = "Stopping"
       /\ killed' = killed \cup {gen}
       /\ UNCHANGED <<gen, proc, queue, unexpected>>
    \/ /\ state = "Failed"
       /\ state' = "Stopped"
       /\ UNCHANGED <<gen, proc, killed, queue, unexpected>>

\* ---- The process side: one goroutine per attempt (supervisor.launch).

Post(type, g) == queue' = Append(queue, [type |-> type, gen |-> g])

LaunchSucceeds(g) ==
    /\ proc[g] = "launching"
    /\ proc' = [proc EXCEPT ![g] = "alive"]
    /\ Post("Launched", g)
    /\ UNCHANGED <<state, gen, killed, unexpected>>

LaunchFails(g) ==
    /\ proc[g] = "launching"
    /\ proc' = [proc EXCEPT ![g] = "dead"]
    /\ Post("LaunchFailed", g)
    /\ UNCHANGED <<state, gen, killed, unexpected>>

\* The ready line matched, or no ready pattern is set. A process that never
\* reports ready is killed at the readiness timeout, which Exits covers.
ReportsReady(g) ==
    /\ proc[g] = "alive"
    /\ proc' = [proc EXCEPT ![g] = "ready"]
    /\ Post("Ready", g)
    /\ UNCHANGED <<state, gen, killed, unexpected>>

Exits(g) ==
    /\ proc[g] \in {"alive", "ready"}
    /\ proc' = [proc EXCEPT ![g] = "dead"]
    /\ Post("Exited", g)
    /\ UNCHANGED <<state, gen, killed, unexpected>>

\* ---- The supervisor applies the oldest observation (Transition).

Rule(s, t) ==
    CASE s = "Starting" /\ t = "Launched"     -> "Starting"
      [] s = "Starting" /\ t = "Ready"        -> "Running"
      [] s = "Starting" /\ t = "LaunchFailed" -> "Failed"
      [] s = "Starting" /\ t = "Exited"       -> "Failed"
      [] s = "Running"  /\ t = "Exited"       -> "Failed"
      [] s = "Stopping" /\ t = "Launched"     -> "Stopping"  \* + Terminate
      [] s = "Stopping" /\ t = "Ready"        -> "Stopping"  \* NoOp
      [] s = "Stopping" /\ t = "LaunchFailed" -> "Stopped"
      [] s = "Stopping" /\ t = "Exited"       -> "Stopped"
      [] OTHER                                -> "Rejected"

Deliver ==
    /\ queue /= <<>>
    /\ LET m == Head(queue)
           r == Rule(state, m.type)
       IN  /\ queue' = Tail(queue)
           /\ UNCHANGED <<gen, proc>>
           /\ IF m.gen /= gen THEN                 \* stale: NoOp
                 UNCHANGED <<state, killed, unexpected>>
              ELSE IF r = "Rejected" THEN          \* ErrUnexpectedEvent
                 /\ unexpected' = TRUE
                 /\ UNCHANGED <<state, killed>>
              ELSE
                 /\ state' = r
                 /\ killed' = IF state = "Stopping" /\ m.type = "Launched"
                                 THEN killed \cup {gen} ELSE killed
                 /\ UNCHANGED unexpected

\* Local actions never touch the agent channel and leave obs as it is.
Quiet == UNCHANGED <<obs, agent>>

Local ==
    /\ \/ Start \/ Stop \/ Retry
       \/ \E g \in Gens : LaunchSucceeds(g) \/ LaunchFails(g) \/ ReportsReady(g) \/ Exits(g)
    /\ Quiet

\* Deliver also records which attempts were observed ready.
DeliverObs ==
    /\ Deliver
    /\ obs' = IF state = "Starting" /\ Head(queue).type = "Ready" /\ Head(queue).gen = gen
                  THEN obs \cup {gen} ELSE obs
    /\ UNCHANGED agent

---------------------------------------------------------------------------
\* Agent channel (internal/agent, internal/app/agents).

\* A frame the supervisor handles: Start and Stop go through the same
\* transition table as local ones. A rejection or no-op changes nothing.
SupervisorStart == Start \/ (state /= "Stopped" /\ UNCHANGED core)
SupervisorStop  == Stop  \/ (state \in {"Stopped", "Stopping"} /\ UNCHANGED core)

\* hostd dials out. It redials only once the old connection's executor has
\* drained (session() waits for its goroutines). appd keeps one session per
\* VM: the newest wins and the older one is closed.
Connect ==
    /\ hs = 0 /\ hq = <<>> /\ nsess < MaxSess
    /\ LET n == nsess + 1 IN
       /\ nsess' = n
       /\ up' = [s \in Sess |-> IF s = n THEN TRUE ELSE IF s = as THEN FALSE ELSE up[s]]
       /\ hs' = n /\ as' = n
       /\ ups' = [s \in Sess |-> IF s = as THEN NoFrame ELSE ups[s]]
    /\ sent' = "none"                      \* a status frame follows on connect
    /\ vst' = NoFrame /\ fresh' = FALSE     \* appd's pending results go with the old session
    /\ UNCHANGED <<core, obs, wire, hq, nextCmd, cmdAct, sentOn, applied>>

\* Network failure, or either side closing the transport.
Break(s) ==
    /\ up[s]
    /\ up' = [up EXCEPT ![s] = FALSE]
    /\ UNCHANGED <<core, obs, nsess, hs, as, wire, hq, sent, ups, vst, fresh,
                   nextCmd, cmdAct, sentOn, applied>>

\* hostd's read or write fails: it drops what it had not read. The executor
\* keeps draining hq, with a cancelled context.
HostdNoticesDown ==
    /\ hs /= 0 /\ ~up[hs]
    /\ wire' = [wire EXCEPT ![hs] = <<>>]
    /\ hs' = 0 /\ sent' = "none"
    /\ UNCHANGED <<core, obs, nsess, up, as, hq, ups, vst, fresh, nextCmd, cmdAct, sentOn, applied>>

\* appd's read fails or the read deadline passes: the session is gone, and
\* with it the status, the heartbeat clock and every pending result.
AppdNoticesDown ==
    /\ as /= 0 /\ (~up[as] \/ ~fresh)
    /\ up' = [up EXCEPT ![as] = FALSE]
    /\ ups' = [ups EXCEPT ![as] = NoFrame]
    /\ as' = 0 /\ vst' = NoFrame /\ fresh' = FALSE
    /\ UNCHANGED <<core, obs, nsess, hs, wire, hq, sent, nextCmd, cmdAct, sentOn, applied>>

\* Service.Send: a fresh random id, written to the current session. Nothing
\* is retried; an operator who retries sends a new command.
AppdSends(a) ==
    /\ as /= 0 /\ up[as] /\ nextCmd < MaxCmds
    /\ LET c == nextCmd + 1 IN
       /\ nextCmd' = c
       /\ cmdAct' = [cmdAct EXCEPT ![c] = a]
       /\ sentOn' = [sentOn EXCEPT ![c] = as]
       /\ wire' = [wire EXCEPT ![as] = Append(@, [id |-> c, act |-> a])]
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, hq, sent, ups, vst, fresh, applied>>

\* Seeded bug, not in the real code: after a reconnect appd resends a command
\* it wrote to an earlier session, not knowing whether hostd ran it.
AppdReplays(c) ==
    /\ ReplayOnReconnect
    /\ as /= 0 /\ up[as] /\ sentOn[c] \in 1..(as - 1)
    /\ wire' = [wire EXCEPT ![as] = Append(@, [id |-> c, act |-> cmdAct[c]])]
    /\ sentOn' = [sentOn EXCEPT ![c] = as]
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, hq, sent, ups, vst, fresh, nextCmd, cmdAct, applied>>

\* hostd's reader moves a frame to the bounded queue, or answers "agent busy".
\* It may still read what the kernel buffered before the connection broke.
HostdReads ==
    /\ hs /= 0 /\ wire[hs] /= <<>>
    /\ wire' = [wire EXCEPT ![hs] = Tail(@)]
    /\ hq' = IF Len(hq) < QCap THEN Append(hq, Head(wire[hs])) ELSE hq
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, sent, ups, vst, fresh, nextCmd, cmdAct, sentOn, applied>>

\* hostd's executor runs the oldest queued command through the supervisor.
\* On a live connection it always runs. After the connection ended its
\* context is cancelled, and the select in Supervisor.command may take either
\* the inbox or ctx.Done, so the command may or may not run.
Execute ==
    /\ hq /= <<>>
    /\ LET m == Head(hq) IN
       /\ hq' = Tail(hq)
       /\ \/ /\ (IF m.act = "start" THEN SupervisorStart ELSE SupervisorStop)
             /\ applied' = [applied EXCEPT ![m.id] = IF @ < 2 THEN @ + 1 ELSE 2]
          \/ /\ hs = 0
             /\ UNCHANGED <<core, applied>>
    /\ UNCHANGED <<obs, nsess, up, hs, as, wire, sent, ups, vst, fresh, nextCmd, cmdAct, sentOn>>

\* hostd reports on connect and whenever its state changes (1 s poll).
HostdReports ==
    /\ hs /= 0 /\ up[hs] /\ sent /= state
    /\ ups' = [ups EXCEPT ![hs] = [st |-> state, g |-> gen]]
    /\ sent' = state
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, wire, hq, vst, fresh, nextCmd, cmdAct, sentOn, applied>>

\* appd reads a status frame of its current session. hostd's frames are
\* kept as the newest unread one: reading every frame in order reaches the
\* same views, and it keeps the state space small.
AppdReadsStatus ==
    /\ as /= 0 /\ ups[as] /= NoFrame
    /\ vst' = ups[as] /\ fresh' = TRUE
    /\ ups' = [ups EXCEPT ![as] = NoFrame]
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, wire, hq, sent, nextCmd, cmdAct, sentOn, applied>>

\* hostd's heartbeat reaches appd on the matching live connection.
Heartbeat ==
    /\ hs /= 0 /\ hs = as /\ up[as] /\ ~fresh
    /\ fresh' = TRUE
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, wire, hq, sent, ups, vst, nextCmd, cmdAct, sentOn, applied>>

\* StaleAfter passes with no frame.
GoesSilent ==
    /\ fresh /\ fresh' = FALSE
    /\ UNCHANGED <<core, obs, nsess, up, hs, as, wire, hq, sent, ups, vst, nextCmd, cmdAct, sentOn, applied>>

Next ==
    \/ Local \/ DeliverObs
    \/ Connect \/ HostdNoticesDown \/ AppdNoticesDown
    \/ \E s \in Sess : Break(s)
    \/ \E a \in Acts : AppdSends(a)
    \/ \E c \in Cmds : AppdReplays(c)
    \/ HostdReads \/ Execute \/ HostdReports
    \/ AppdReadsStatus \/ Heartbeat \/ GoesSilent

\* The supervisor drains its channel, every launch resolves, and a process
\* that was asked to stop does exit. A process nobody stopped may run forever.
Fairness ==
    /\ WF_vars(DeliverObs)
    /\ \A g \in Gens : WF_vars((LaunchSucceeds(g) \/ LaunchFails(g)) /\ Quiet)
    /\ \A g \in Gens : WF_vars(g \in killed /\ Exits(g) /\ Quiet)

Spec == Init /\ [][Next]_vars /\ Fairness

---------------------------------------------------------------------------
\* Safety.

\* The UI reports Running only after the process was observed ready.
RunningOnlyAfterObservedReady ==
    state = "Running" => proc[gen] \in {"ready", "dead"}

\* No process outlives a stop request unnoticed, and none but the current
\* attempt runs without having been asked to stop.
OnlyCurrentAttemptUnstopped ==
    \A g \in Gens : (proc[g] \in Live /\ g \notin killed) => g = gen

\* Stopped and Failed mean no process of any attempt is running.
IdleMeansNoProcess ==
    state \in {"Stopped", "Failed"} => \A g \in Gens : proc[g] \notin Live

\* Every observation the supervisor can produce has a row in the table.
TableCoversObservations == ~unexpected

\* ---- Agent channel.

\* What the operator sees for this VM (Service.View).
Shown == IF as = 0 \/ vst = NoFrame \/ ~fresh THEN "Unknown" ELSE vst.st

\* The operator is never shown Running unless the supervisor observed that
\* attempt ready. Frames only carry what hostd's state was.
ShownRunningWasObservedReady == Shown = "Running" => vst.g \in obs

\* No session, no status on it, or a stale heartbeat: Unknown, never the
\* last known state.
SilentOrDisconnectedIsUnknown == (as = 0 \/ vst = NoFrame \/ ~fresh) => Shown = "Unknown"

\* A status never leaks from one connection to the next.
NoStatusWithoutSession == as = 0 => (vst = NoFrame /\ ~fresh)

\* hostd never runs one command id twice: it does not retry after a
\* reconnect and appd does not resend.
CommandAppliedAtMostOnce == \A c \in Cmds : applied[c] <= 1

\* The bounded queue holds.
QueueBounded == Len(hq) <= QCap

\* Liveness: a stop always settles.
StopSettles == state = "Stopping" ~> state = "Stopped"

=============================================================================
