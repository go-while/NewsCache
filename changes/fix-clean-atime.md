Bug fixes:
- newscacheclean no longer changes the access times of the group databases
  it looks at. On a file system with access times the next run took them
  for reads, so with the spool over `SpoolSize` groups read recently could
  be removed before groups that hadn't been read for months.
