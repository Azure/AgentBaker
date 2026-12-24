#!/bin/bash

Describe 'localdns-fallback.sh'
# Tests the kernel-NAT fallback in
# parts/linux/cloud-init/artifacts/localdns-fallback.sh.
#
# The script shells out to iptables, systemctl, curl and jq. Each Describe below
# replaces the ones it needs with functions, so the real control flow runs
# against synthetic output rather than the node's networking.
#------------------------------------------------------------------------------
    FALLBACK="./parts/linux/cloud-init/artifacts/localdns-fallback.sh"

    Describe 'wait_for_vnet_dns'
        setup() {
            TMPD=$(mktemp -d)
            RESOLV="$TMPD/resolv.conf"
            RESOLV_WAIT_SECONDS=1
            __SOURCED__=1 . "$FALLBACK"
            RESOLV="$TMPD/resolv.conf"
            RESOLV_WAIT_SECONDS=1
        }
        cleanup() { rm -rf "$TMPD"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'returns the first nameserver that is not the node listener'
            printf 'nameserver 169.254.10.10\nnameserver 168.63.129.16\nnameserver 10.0.0.53\n' > "$RESOLV"
            When call wait_for_vnet_dns
            The output should equal "168.63.129.16"
        End

        # Until networkctl reload lands, the file still holds the drop-in state:
        # DNS=169.254.10.10 with UseDNS=false, i.e. our own listener and nothing
        # else. Reading it once here would yield no upstream at all.
        It 'does not accept the node listener as an upstream'
            printf 'nameserver 169.254.10.10\n' > "$RESOLV"
            When call wait_for_vnet_dns
            The status should be failure
            The output should equal ""
        End

        It 'treats an empty resolv.conf as not yet converged'
            : > "$RESOLV"
            When call wait_for_vnet_dns
            The status should be failure
        End

        # The reason this function polls at all: ExecStopPost removes the drop-in
        # and runs 'networkctl reload', which is asynchronous, so the upstream can
        # appear after the wait has already started. Reading once would return
        # failure here and leave the node with no fallback at all.
        It 'picks up an upstream that appears after the wait has started'
            RESOLV_WAIT_SECONDS=5
            printf 'nameserver 169.254.10.10\n' > "$RESOLV"
            # Rename rather than write in place so the poll can never observe a
            # half-written file.
            ( sleep 1
              printf 'nameserver 169.254.10.10\nnameserver 168.63.129.16\n' > "${RESOLV}.new"
              mv "${RESOLV}.new" "$RESOLV" ) &
            When call wait_for_vnet_dns
            The output should equal "168.63.129.16"
        End
    End

    Describe 'kube_dns_chain'
        setup() {
            __SOURCED__=1 . "$FALLBACK"
            iptables() {
                cat <<'EOF'
-A KUBE-SERVICES -d 172.16.0.1/32 -p tcp -m comment --comment "default/kubernetes:https cluster IP" -m tcp --dport 443 -j KUBE-SVC-NPX46M4PTMTKRN6Y
-A KUBE-SERVICES -d 172.16.0.10/32 -p udp -m comment --comment "kube-system/kube-dns:dns cluster IP" -m udp --dport 53 -j KUBE-SVC-TCOU7JCQXEZGVUNU
-A KUBE-SERVICES -d 172.16.0.10/32 -p tcp -m comment --comment "kube-system/kube-dns:dns-tcp cluster IP" -m tcp --dport 53 -j KUBE-SVC-ERIFXISQEP7F7OF4
EOF
            }
        }
        BeforeEach 'setup'

        It 'reads the udp kube-dns chain off KUBE-SERVICES'
            When call kube_dns_chain udp dns
            The output should equal "KUBE-SVC-TCOU7JCQXEZGVUNU"
        End

        It 'reads the tcp kube-dns chain off KUBE-SERVICES'
            When call kube_dns_chain tcp dns-tcp
            The output should equal "KUBE-SVC-ERIFXISQEP7F7OF4"
        End

        # The name is read rather than recomputed from a hash, so an upstream
        # rename surfaces as "not found" -- and apply refuses -- instead of a
        # silently wrong jump.
        It 'returns nothing when the service is absent'
            When call kube_dns_chain udp nonexistent
            The output should equal ""
        End
    End

    Describe 'add_spread'
        setup() {
            __SOURCED__=1 . "$FALLBACK"
            iptables() { echo "iptables $*"; }
        }
        BeforeEach 'setup'

        # The 1/(n-i) ladder kube-proxy uses: 1/3, then 1/2, then the last rule
        # takes whatever the earlier draws did not. That yields an even split.
        It 'gives each of three backends an equal share'
            When call add_spread udp 10.244.0.5 10.244.1.7 10.244.2.9
            The output should include "--probability 0.33333"
            The output should include "--probability 0.50000"
            The output should include "DNAT --to-destination 10.244.2.9:53"
        End

        It 'emits a single unconditional rule for one backend'
            When call add_spread udp 10.244.0.5
            The output should not include "--probability"
            The output should include "DNAT --to-destination 10.244.0.5:53"
        End
    End

    Describe 'clear_rules'
        setup() {
            __SOURCED__=1 . "$FALLBACK"
            CALLS="$(mktemp)"
            # -D succeeds once per hook, then fails, so the delete loop terminates.
            iptables() {
                echo "$*" >> "$CALLS"
                case "$*" in
                    *"-D PREROUTING"*|*"-D OUTPUT"*)
                        grep -c -- "$*" "$CALLS" | grep -q '^1$' && return 0
                        return 1 ;;
                esac
                return 0
            }
        }
        cleanup() { rm -f "$CALLS"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'removes the jumps from both hooks, then flushes and deletes the chain'
            When call clear_rules
            The contents of file "$CALLS" should include "-D PREROUTING -j LOCALDNS-FALLBACK"
            The contents of file "$CALLS" should include "-D OUTPUT -j LOCALDNS-FALLBACK"
            The contents of file "$CALLS" should include "-F LOCALDNS-FALLBACK"
            The contents of file "$CALLS" should include "-X LOCALDNS-FALLBACK"
        End
    End

    Describe 'apply_rules gating'
        setup() {
            TMPD=$(mktemp -d)
            LOCALDNS_LIMITS_SCRIPT="./parts/linux/cloud-init/artifacts/localdns-limits.sh"
            LOCALDNS_EVENTS_DIR="$TMPD/events"
            LOCALDNS_FALLBACK_TELEMETRY_DIR="$TMPD/runtime"
            __SOURCED__=1 . "$FALLBACK"
            RESOLV="$TMPD/resolv.conf"
            RESOLV_WAIT_SECONDS=1
            CILIUM_SOCK="$TMPD/absent.sock"
            printf 'nameserver 168.63.129.16\n' > "$RESOLV"
            LOCALDNS_STATE=failed
            systemctl() { echo "$LOCALDNS_STATE"; }
            iptables() { case "$*" in *"-D "*) return 1 ;; esac; return 0; }
        }
        cleanup() { rm -rf "$TMPD"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        # Redirecting while localdns is serving would silently take its traffic
        # away. Only terminal 'failed' is a safe moment.
        It 'refuses while localdns is active, without a retry'
            LOCALDNS_STATE=active
            When run apply_rules
            The status should equal "$EXIT_NO_RETRY"
            The stderr should include "not failed; not redirecting"
        End

        It 'refuses while localdns is still activating, without a retry'
            LOCALDNS_STATE=activating
            When run apply_rules
            The status should equal "$EXIT_NO_RETRY"
            The stderr should include "not failed; not redirecting"
        End

        # After a network outage the upstream comes back later; the unit retries.
        It 'fails transiently when no usable upstream is present'
            printf 'nameserver 169.254.10.10\n' > "$RESOLV"
            When run apply_rules
            The status should equal "$EXIT_RETRY"
            The stderr should include "no upstream nameserver"
        End

        It 'exports the upstream timeout and preserves the fallback exit status'
            RESOLV_WAIT_SECONDS=0
            : > "$RESOLV"
            read_fallback_event() {
                (apply_rules) || echo "fallback status=$?"
                jq -r '"\(.TaskName)|\(.Message)"' "$LOCALDNS_EVENTS_DIR"/*.json
            }
            When call read_fallback_event
            The output should include 'fallback status=1'
            The output should include 'AKS.Runtime.localDNS.fallback.Failed|no upstream nameserver'
            The stderr should include 'no upstream nameserver'
        End

        It 'preserves the fallback exit status when telemetry cannot be written'
            RESOLV_WAIT_SECONDS=0
            : > "$RESOLV"
            LOCALDNS_EVENTS_DIR="$RESOLV/events"
            When run apply_rules
            The status should equal 1
            The stderr should include 'no upstream nameserver'
            The stderr should include 'Failed to write LocalDNS fallback failure event'
        End

        It 'logs every retry but reports one event across concurrent attempts'
            RESOLV_WAIT_SECONDS=0
            : > "$RESOLV"
            retry_fallback() {
                (apply_rules; :) 2>"$TMPD/first.log" &
                first=$!
                (apply_rules; :) 2>"$TMPD/second.log" &
                second=$!
                wait "$first" || echo "first=$?"
                wait "$second" || echo "second=$?"
                jq -sr 'length' "$LOCALDNS_EVENTS_DIR"/*.json
            }
            When call retry_fallback
            The output should equal "first=1
second=1
1"
            The contents of file "$TMPD/first.log" should include 'no upstream nameserver'
            The contents of file "$TMPD/second.log" should include 'no upstream nameserver'
        End

        It 'retries telemetry delivery and reports again after LocalDNS recovers'
            RESOLV_WAIT_SECONDS=0
            : > "$RESOLV"
            report_after_recovery() {
                (LOCALDNS_EVENTS_DIR="$RESOLV/events"; apply_rules) || echo "delivery failed=$?"
                (apply_rules) || echo "reported=$?"
                localdns_reset_fallback_failure
                (apply_rules) || echo "reported again=$?"
                jq -sr 'length' "$LOCALDNS_EVENTS_DIR"/*.json
            }
            When call report_after_recovery
            The output should equal "delivery failed=1
reported=1
reported again=1
2"
            The stderr should include 'Failed to write LocalDNS fallback failure event'
        End

        It 'fails transiently when neither kube-proxy chains nor a cilium socket are found'
            When run apply_rules
            The status should equal "$EXIT_RETRY"
            The stderr should include "neither kube-proxy kube-dns chains nor a Cilium agent socket"
        End
    End

    Describe 'apply_rules on a kube-proxy node'
        setup() {
            TMPD=$(mktemp -d)
            LOCALDNS_LIMITS_SCRIPT="./parts/linux/cloud-init/artifacts/localdns-limits.sh"
            LOCALDNS_EVENTS_DIR="$TMPD/events"
            LOCALDNS_FALLBACK_TELEMETRY_DIR="$TMPD/runtime"
            __SOURCED__=1 . "$FALLBACK"
            RESOLV="$TMPD/resolv.conf"
            RESOLV_WAIT_SECONDS=1
            CILIUM_SOCK="$TMPD/absent.sock"
            RULES="$TMPD/rules"
            printf 'nameserver 168.63.129.16\n' > "$RESOLV"
            systemctl() { echo failed; }
            iptables() {
                echo "$*" >> "$RULES"
                case "$*" in
                    # clear_rules deletes until -D fails; real iptables fails once
                    # the rule is gone, so the mock must too or the loop spins.
                    *"-D "*) return 1 ;;
                    *"-S KUBE-SERVICES"*)
                        echo '-A KUBE-SERVICES -d 172.16.0.10/32 -p udp -m comment --comment "kube-system/kube-dns:dns cluster IP" -m udp --dport 53 -j KUBE-SVC-TCOU7JCQXEZGVUNU'
                        echo '-A KUBE-SERVICES -d 172.16.0.10/32 -p tcp -m comment --comment "kube-system/kube-dns:dns-tcp cluster IP" -m tcp --dport 53 -j KUBE-SVC-ERIFXISQEP7F7OF4'
                        ;;
                esac
                return 0
            }
        }
        cleanup() { rm -rf "$TMPD"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        It 'redirects the node listener at the VNet DNS over udp and tcp'
            When call apply_rules
            The stderr should include "applied (kube-proxy)"
            The contents of file "$RULES" should include "-d 169.254.10.10/32 -p udp --dport 53 -j DNAT --to-destination 168.63.129.16:53"
            The contents of file "$RULES" should include "-d 169.254.10.10/32 -p tcp --dport 53 -j DNAT --to-destination 168.63.129.16:53"
        End

        # The ClusterIP is deliberately not a target: the nat table is traversed
        # once per connection and DNAT is terminal, so rewriting .11 to the
        # ClusterIP would consume the traversal KUBE-SERVICES needed to translate
        # it into a pod IP. Jump straight into kube-proxy's service chain instead.
        It 'jumps the cluster listener into kube-proxy own kube-dns chains'
            When call apply_rules
            The stderr should include "applied"
            The contents of file "$RULES" should include "-d 169.254.10.11/32 -p udp --dport 53 -j KUBE-SVC-TCOU7JCQXEZGVUNU"
            The contents of file "$RULES" should include "-d 169.254.10.11/32 -p tcp --dport 53 -j KUBE-SVC-ERIFXISQEP7F7OF4"
        End

        It 'never DNATs the cluster listener at a ClusterIP'
            When call apply_rules
            The stderr should include "applied"
            The contents of file "$RULES" should not include "-d 169.254.10.11/32 -p udp --dport 53 -j DNAT"
        End

        It 'inserts the chain ahead of everything else in nat'
            When call apply_rules
            The stderr should include "applied"
            The contents of file "$RULES" should include "-I PREROUTING 1 -j LOCALDNS-FALLBACK"
            The contents of file "$RULES" should include "-I OUTPUT 1 -j LOCALDNS-FALLBACK"
        End

        It 'reports a new outage after successfully installing fallback rules'
            RESOLV_WAIT_SECONDS=0
            report_after_fallback_success() {
                : > "$RESOLV"
                (apply_rules) || echo "first outage=$?"
                printf 'nameserver 168.63.129.16\n' > "$RESOLV"
                apply_rules || return 1
                : > "$RESOLV"
                (apply_rules) || echo "second outage=$?"
                jq -sr 'length' "$LOCALDNS_EVENTS_DIR"/*.json
            }
            When call report_after_fallback_success
            The output should equal "first outage=1
second outage=1
2"
            The stderr should include 'applied (kube-proxy)'
        End
    End

    Describe 'apply_rules on a cilium node'
        setup() {
            TMPD=$(mktemp -d)
            __SOURCED__=1 . "$FALLBACK"
            RESOLV="$TMPD/resolv.conf"
            RESOLV_WAIT_SECONDS=1
            CILIUM_SOCK="$TMPD/cilium.sock"
            RULES="$TMPD/rules"
            printf 'nameserver 168.63.129.16\n' > "$RESOLV"
            # [ -S ] needs a real unix socket, so stand in for the probe itself.
            cilium_agent_present() { return 0; }
            HOST_ROUTING=true
            AGENT_ANSWERS=true
            BACKENDS="10.244.0.5
10.244.1.7"
            systemctl() { echo failed; }
            iptables() {
                echo "$*" >> "$RULES"
                case "$*" in *"-D "*) return 1 ;; esac
                return 0
            }
            kube_dns_chain() { echo ""; }
            cilium_config() {
                [ "$AGENT_ANSWERS" = true ] || return 7
                echo "{\"status\":{\"daemonConfigurationMap\":{\"EnableHostLegacyRouting\":${HOST_ROUTING}}}}"
            }
            cilium_kube_dns_backends() { echo "$BACKENDS"; }
        }
        cleanup() { rm -rf "$TMPD"; }
        BeforeEach 'setup'
        AfterEach 'cleanup'

        # eBPF host routing redirects pod egress past netfilter entirely, so a
        # nat rule would never see the packet. Refusing is the honest answer.
        It 'refuses when cilium uses eBPF host routing, without a retry'
            HOST_ROUTING=false
            When run apply_rules
            The status should equal "$EXIT_NO_RETRY"
            The stderr should include "bypasses netfilter"
        End

        # Previously indistinguishable from eBPF host routing.
        It 'fails transiently when the agent does not answer'
            AGENT_ANSWERS=false
            When run apply_rules
            The status should equal "$EXIT_RETRY"
            The stderr should include "Cilium agent did not answer"
        End

        It 'fails transiently when the agent reports no active backends'
            BACKENDS=""
            When run apply_rules
            The status should equal "$EXIT_RETRY"
            The stderr should include "no active kube-dns backends"
        End

        It 'spreads the cluster listener across the reported backends'
            When call apply_rules
            The stderr should include "applied (cilium)"
            The contents of file "$RULES" should include "DNAT --to-destination 10.244.0.5:53"
            The contents of file "$RULES" should include "DNAT --to-destination 10.244.1.7:53"
        End

        It 'still redirects the node listener at the VNet DNS'
            When call apply_rules
            The stderr should include "applied (cilium)"
            The contents of file "$RULES" should include "-d 169.254.10.10/32 -p udp --dport 53 -j DNAT --to-destination 168.63.129.16:53"
        End
    End
End

Describe 'localdns-fallback.service unit wiring'
# These directives are what make the handoff work, and each one has a failure
# mode that is silent if it regresses. They were asserted in the e2e scenario
# against 'systemctl show' on a live node; that is a VM and a crash storm to
# learn whether a line is present in a file the VHD ships verbatim.
#
# What stays in e2e is the half this cannot cover: that the directives actually
# bind. ExecCondition= in particular is proven behaviourally there -- start the
# unit while localdns is healthy and assert the unit is skipped rather than
# left 'failed' -- which goes red if the directive is removed, whereas a grep
# only proves someone typed it.
#------------------------------------------------------------------------------
    UNIT="./parts/linux/cloud-init/artifacts/localdns-fallback.service"
    LOCALDNS_UNIT="./parts/linux/cloud-init/artifacts/localdns.service"

    # Without this the unit lands in 'failed' on a node whose localdns recovered:
    # OnFailure= fires on every failed start attempt, not only the terminal one,
    # and apply exits 1 on all of them. ExecStart= has no exit code meaning
    # "nothing to do", so the gate has to be a condition rather than a return.
    It 'gates activation on terminal localdns via ExecCondition'
        When run grep -q "^ExecCondition=/usr/bin/systemctl is-failed localdns.service$" "$UNIT"
        The status should be success
    End

    # No daemon and no socket: ExecStart installs nat rules and exits. Without
    # RemainAfterExit the unit would go inactive immediately and 'systemctl stop'
    # would never run ExecStop, so the rules would outlive a recovered localdns.
    It 'is Type=oneshot'
        When run grep -q "^Type=oneshot$" "$UNIT"
        The status should be success
    End

    It 'is RemainAfterExit=yes'
        When run grep -q "^RemainAfterExit=yes$" "$UNIT"
        The status should be success
    End

    It 'tears the rules down via ExecStop'
        When run grep -q "^ExecStop=/opt/azure/containers/localdns/localdns-fallback.sh clear$" "$UNIT"
        The status should be success
    End

    # OnFailure= can fire once per restart attempt while localdns works through
    # its 720/5 budget -- six times on systemd 255. Those gated no-ops would
    # spend the default 5-start allowance and systemd would then refuse the one
    # start that matters.
    It 'has an unbounded start budget so early no-op fires cannot rate-limit the real one'
        When run grep -q "^StartLimitIntervalSec=0$" "$UNIT"
        The status should be success
    End

    # A refusal caused by a network outage (no upstream nameserver, Cilium agent
    # not answering) clears once the network is back; without a retry the
    # fallback stays dead.
    It 'retries a failed apply'
        When run grep -q "^Restart=on-failure$" "$UNIT"
        The status should be success
    End

    It 'retries every 10 seconds'
        When run grep -q "^RestartSec=10$" "$UNIT"
        The status should be success
    End

    It 'does not retry a permanent refusal (EXIT_NO_RETRY in localdns-fallback.sh)'
        exit_no_retry=$(sed -n 's/^EXIT_NO_RETRY=//p' ./parts/linux/cloud-init/artifacts/localdns-fallback.sh)
        When run grep -q "^RestartPreventExitStatus=${exit_no_retry}$" "$UNIT"
        The status should be success
    End

    # Resolving a Conflicts= would STOP localdns, and a stop resets its restart
    # counter -- so it would never spend the 720/5 budget, never reach terminal
    # 'failed', and defeat both this handoff and the state NPD observes.
    It 'declares no Conflicts= on localdns.service'
        When run grep -qE "^Conflicts=.*localdns\.service" "$UNIT"
        The status should be failure
    End

    # The unit is activated only through OnFailure=. An [Install] section would
    # let 'systemctl enable' start it at boot, before localdns has ever run.
    It 'is not installable, so it can never start at boot'
        When run grep -q "^\[Install\]$" "$UNIT"
        The status should be failure
    End

    It 'is started by localdns.service OnFailure='
        When run grep -q "^OnFailure=localdns-fallback.service$" "$LOCALDNS_UNIT"
        The status should be success
    End

    # The synchronous stop is the ONLY handoff back. Without it a recovering
    # localdns would bind .10/.11 while the nat chain still rewrote traffic past
    # the listeners it had just bound.
    It 'is stopped by localdns.service before it serves again'
        When run grep -q "^ExecStartPre=-/usr/bin/systemctl stop localdns-fallback.service$" "$LOCALDNS_UNIT"
        The status should be success
    End
End

Describe 'localdns-fallback.sh binds nothing'
# The fallback is kernel NAT precisely so it cannot share a failure mode with
# the CoreDNS it backs up: a second resolver would inherit the same binary and
# the same corefile directives and die the same way. A listener creeping back in
# would also collide with localdns on recovery.
#------------------------------------------------------------------------------
    It 'runs no CoreDNS and opens no socket'
        When run grep -qE "coredns|-conf |bind " "./parts/linux/cloud-init/artifacts/localdns-fallback.sh"
        The status should be failure
    End
End
