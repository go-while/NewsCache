Bug fixes:
* In List, Read and PostTo, an exact name and one with * can match a group
  equally well, and the first of them counted: "Read at.x*,!at.x" let
  clients read at.x, and "Read !at.x*,at.x" didn't. The exact name counts
  now, whatever the order.
