Bug fixes:
* When updatenews -g found a group's database damaged, it gave up the block
  of up to 10000 numbers it was at, and the new database didn't take the
  articles of the next blocks: the prefetch left the group empty until the
  next run. It starts the group again now.
