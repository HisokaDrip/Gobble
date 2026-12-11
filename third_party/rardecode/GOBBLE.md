# rardecode, as used by Gobble

This is [github.com/nwaples/rardecode](https://github.com/nwaples/rardecode)
v2.4.6 (BSD 2-Clause licence, see LICENSE), with changes for speed:

- `bit_reader.go`: the RAR5 bit reader fetches the compressed data in bulk
  instead of one byte at a time through several interface calls. It never
  reads past the end of the current block, so everything downstream sees
  the same stream position as before.
- `huffman.go`, `decode50.go`: `readSym5`, a RAR5 symbol decoder that calls
  the bit reader directly instead of through an interface, with a packed
  quick-lookup table, and its common case written out in the decode loop.
- The bit reader tops up its 64-bit cache with one 8-byte load.

Every extracted file is still checked against the CRC32 or BLAKE2 checksum
stored in the archive.
