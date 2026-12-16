Bug fixes:
- A process killed while it freed the last record before a spool
  database's free space (SIGKILL, the OOM killer) no longer leaves the
  free list's last block ending short of the file.
