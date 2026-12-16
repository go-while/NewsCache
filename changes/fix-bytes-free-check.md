Bug fixes:
- A spool database whose free-space counter went wrong after a process
  was killed while freeing a record (SIGKILL, the OOM killer) is no
  longer moved aside as damaged, with all its cached records: the
  counter is only a statistic.
