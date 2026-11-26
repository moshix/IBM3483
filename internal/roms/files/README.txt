The build script (build.bash) copies the verified terminal
ROM image into this directory so it is embedded in the binaries:

  ibm3483ROM.bin      IBM 3483 (80000-FFFFF, 512K)
  ibm3472_part1.bin   IBM 3472, even bytes of C0000-FFFFF
  ibm3472_part2.bin   IBM 3472, odd bytes of C0000-FFFFF

The *.bin files are IBM firmware and are not committed (see .gitignore).
