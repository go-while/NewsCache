Bug fixes:
- A news server that answers commands it doesn't know with 400 and keeps
  the connection open: NewsCache took the 400 to OVER for a close,
  connected again until Retries ran out, and clients got 403 instead of
  the overview. OVER and LISTGROUP now count as not supported when a new
  connection answers 400 too (or no retry is left), and XOVER is used.
  After a login (User, Password), OVER isn't sent to a server whose
  CAPABILITIES doesn't list it.
