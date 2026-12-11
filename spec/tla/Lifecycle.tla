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
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANT MaxGen   \* number of process attempts explored

Gens  == 1..MaxGen
Live  == {"launching", "alive", "ready"}

VARIABLES
    state,      \* Machine.State
    gen,        \* Machine.Gen: the current attempt, 0 before the first
    proc,       \* proc[g]: the real process of attempt g
    killed,     \* attempts the supervisor has cancelled or terminated
    queue,      \* observations posted to the supervisor, oldest first
    unexpected  \* TRUE once an observation hit a pair missing from the table

vars == <<state, gen, proc, killed, queue, unexpected>>

TypeOK ==
    /\ state \in {"Stopped", "Starting", "Running", "Stopping", "Failed"}
    /\ gen \in 0..MaxGen
    /\ proc \in [Gens -> {"none", "launching", "alive", "ready", "dead"}]
    /\ killed \subseteq Gens
    /\ queue \in Seq([type : {"Launched", "Ready", "LaunchFailed", "Exited"}, gen : Gens])
    /\ unexpected \in BOOLEAN

Init ==
    /\ state = "Stopped"
    /\ gen = 0
    /\ proc = [g \in Gens |-> "none"]
    /\ killed = {}
    /\ queue = <<>>
    /\ unexpected = FALSE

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

Next ==
    \/ Start \/ Stop \/ Retry \/ Deliver
    \/ \E g \in Gens : LaunchSucceeds(g) \/ LaunchFails(g) \/ ReportsReady(g) \/ Exits(g)

\* The supervisor drains its channel, every launch resolves, and a process
\* that was asked to stop does exit. A process nobody stopped may run forever.
Fairness ==
    /\ WF_vars(Deliver)
    /\ \A g \in Gens : WF_vars(LaunchSucceeds(g) \/ LaunchFails(g))
    /\ \A g \in Gens : WF_vars(g \in killed /\ Exits(g))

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

\* Liveness: a stop always settles.
StopSettles == state = "Stopping" ~> state = "Stopped"

=============================================================================
