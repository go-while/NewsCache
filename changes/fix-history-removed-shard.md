Bug fixes:
* With History on, a session that was open while newscacheclean removed the
  history (it took more than half of SpoolSize) went on using the removed
  files: what it added was lost, so an offline client got 430 for a
  Message-ID whose article the spool holds, and the disk space stayed in
  use until the session ended. It uses the new files now.
