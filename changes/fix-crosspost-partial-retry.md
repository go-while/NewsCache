Bug fixes:
- A post queued for several news servers went to .badArticles when one
  server refused it while another failed (offline, unreachable or an
  error reply), so that server never got it. It stays queued now until
  every server not yet reached has had it.
- A post that one news server refused while another one was offline is
  queued for the offline one (240), as when one server took it; it got
  441 before and the offline server never saw it.
