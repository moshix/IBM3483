# The 3270 Protocol as Implemented in ibm3483

A specification for building a greenfield TN3270 / TN3270E emulator.

This document describes the 3270 protocol behaviour of the ibm3483
project. It covers the network transport, the 3270 data stream, the
presentation space, the field logic, the operator (keyboard) model and
the inbound replies. The target reader is another LLM or engineer who
will write a **new** 3270 emulator from this text alone, without the
ibm3483 sources.

It uses three notations together:

| Notation | Used for |
|---|---|
| **SDL-style state machines** (SDL/PR-like text) | reactive parts: the telnet IAC parser, option negotiation, TN3270E negotiation, keyboard lock |
| **PlusCal-style algorithms** | sequential procedures: the order interpreter, Program Tab, Read Modified, keyboard editing |
| **Explicit binary data definitions** | every byte layout on the wire and every bit field |

---

## 0. Scope and sources

### 0.1 What is in scope

- Telnet transport: the IAC parser, option negotiation, record framing
  (RFC 854/855, RFC 885 EOR, RFC 856 BINARY, RFC 1091 TERMINAL-TYPE).
- Classic TN3270 (RFC 1576) and TN3270E (RFC 2355), including the
  fallback from TN3270E to TN3270.
- The 3270 data stream: commands, the WCC, orders, buffer addressing,
  field and extended attributes, Write Structured Field, Query Reply.
- BIND image / UNBIND / SSCP-LU data (TN3270E).
- The operator model of a 3274 control unit in CUT mode: typing,
  field rules, cursor movement, editing keys, AID keys, keyboard locks
  (the OIA "X" states).
- EBCDIC code pages.
- The display semantics the IBM 3483 firmware uses for what it shows:
  attribute-to-colour rules, highlighting, non-display, the OIA line,
  the 122-key keyboard layout (Appendix B).

### 0.2 What is out of scope

Everything specific to the **coax** link between the 3274 and the 3483:
coax commands (POLL, LOAD ADDRESS COUNTER, WRITE DATA, ...), the terminal
regen-buffer character generator codes, poll responses, the 80186 CPU
emulation, the ROM, NVRAM and setup. A greenfield emulator renders the
presentation space directly and does not need any of it.

### 0.3 Where the protocol lives

In CUT (Control Unit Terminal) mode the **control unit** (a 3274/3174),
not the terminal, owns the 3270 data stream, the field logic and the
keyboard editing. The 3483 terminal firmware only displays what the
control unit writes into its buffer and reports raw keystrokes. The
3483 ROM listing (`ibm3483.listing`) has no 3270 data-stream logic. It
contains no 6-bit address code table, no PF-key AID table and no
terminal-type strings; these were checked by byte search of
`ibm3483ROM.bin`. The protocol is therefore implemented in the Go
package `internal/tn3270`, which emulates the 3274. The 3483 ROM is the
source for the display and keyboard semantics in Appendix B, as
reflected in `internal/controller` and `internal/kbdlayout`.

| Source file | Content |
|---|---|
| `internal/tn3270/telnet.go` | IAC parser, negotiation, TN3270E, framing |
| `internal/tn3270/client.go` | connection lifetime, concurrency |
| `internal/tn3270/codes.go` | constants, buffer addressing |
| `internal/tn3270/screen.go` | presentation space, field navigation |
| `internal/tn3270/outbound.go` | host commands, orders, WSF, BIND |
| `internal/tn3270/inbound.go` | reads, Query Reply |
| `internal/tn3270/operator.go` | keyboard, locks, screen snapshot |
| `internal/tn3270/ebcdic*.go` | code pages |

### 0.4 Notation conventions

**Numbers.** `0xNN` and `NNh` are hexadecimal. Bit masks are written as
hex masks (`0x20`), not in IBM bit numbering. Where IBM numbering
appears, bit 0 is the MSB of a byte.

**Binary definitions** use this form:

```
STRUCT Name (size)
  +off  type     name        ; meaning
END
```

`u8` is one byte, `u16be` is two bytes big-endian, `bytes[n]` is n
bytes, `bytes[*]` runs to the end of the enclosing unit. `BITS` blocks
describe one byte by mask.

**SDL** blocks use `STATE`, `INPUT`, `PROVIDED` (a guard), `TASK` (an
action), `OUTPUT` (bytes sent to the host) and `NEXTSTATE` (`-` means
stay in the same state).

**PlusCal** blocks use `procedure`, `variables`, `while`, `if`,
`either/or`, `goto`/`return` and labels. `:=` is assignment. Buffer
addresses always wrap modulo the buffer size, `N = rows * cols`.

---

## 1. Architecture

```
        +---------------------------- Client -----------------------------+
        |                                                                  |
host <--+--> Stream (telnet.go)  <-->  Session (outbound/inbound.go)       |
 TCP/   |    IAC parser,                 Screen (screen.go)                |
 TLS    |    negotiation,                keyboard state                    |
        |    record framing              ^                                 |
        |                                | Operator API (operator.go)      |
        +--------------------------------+---------------------------------+
                                         |
                        UI / renderer: Screen(), TypeChar, Key, MoveCursor
```

### 1.1 Concurrency model

There are two active processes and one mutex `mu`:

- **Reader** loops on `readRecord` and calls `processRecord` while
  holding `mu`. Telnet negotiation replies are written from inside the
  reader, while the IAC parser runs.
- **Operator** is the UI thread. It calls `TypeChar`, `Key`,
  `MoveCursor` and `Screen` while holding `mu`.

Writes to the socket are serialised by a second mutex `wmu`, so a
negotiation reply from the reader never interleaves with an inbound
record from the operator. `Disconnect` takes **neither** `mu` nor `wmu`.
It only closes the socket. This unblocks a reader stuck in a write, so
a host that stops reading cannot freeze the UI for good.

```pluscal
--algorithm Client
variables mu = FREE, conn = OPEN, screen = EMPTY, changes = 0;

process Reader = "reader"
variables rec;
begin
R0: while conn = OPEN do
R1:   rec := ReadRecord();              \* blocks; runs telnet SDL
      if rec = ERROR then goto Done; end if;
R2:   await mu = FREE; mu := "reader";
      ProcessRecord(rec, IsE());        \* §4; a panic -> session error
      mu := FREE;
R3:   changes := changes + 1;           \* notify UI, lock not held
    end while;
Done: conn := CLOSED; changes := changes + 1;
end process;

process Operator = "ui"
begin
O0: while TRUE do
      either  await mu = FREE; mu := "ui"; TypeChar(r); mu := FREE;
      or      await mu = FREE; mu := "ui"; Key(k);      mu := FREE;
      or      await mu = FREE; mu := "ui"; snap := Snapshot(); mu := FREE;
      or      conn := CLOSED;          \* Disconnect: no lock taken
      end either;
O1:   changes := changes + 1;
    end while;
end process;
end algorithm
```

A `changes` counter goes up on every visible change. The UI may poll
it, or register a callback that the client calls **without** any lock
held.

### 1.2 Connection

- TCP, optionally TLS. The TLS certificate is **not** verified,
  because mainframe TN3270 ports often use self-signed certificates.
  The SNI is set to the host name.
- Dial plus TLS handshake timeout: **10 s**.
- Write timeout per socket write: **20 s**. A failed or timed-out
  write ends the session: the socket is closed and every later write
  fails at once.
- One `Client` object is one session. After `Disconnect` it cannot
  reconnect. A disconnect during the dial aborts the dial.
- If the host closes the connection (EOF), the session ends normally
  and is not an error.

### 1.3 Robustness limits

| Limit | Value | On overflow |
|---|---|---|
| One record, after IAC un-doubling | 64 KiB | session error "record exceeds 64 KB without end-of-record" |
| One subnegotiation (IAC SB ... IAC SE) | 4 KiB | session error |
| Panic while processing a record or a key | n/a | caught; ends this session only, never the process |
| Truncated order at the end of a record | n/a | the write stops there; WCC post-actions still run (§6.2) |
| SBA / RA / EUA address ≥ N | n/a | the write stops; `lastHostError` is set; WCC post-actions still run |

---

## 2. Telnet transport

### 2.1 Constants

```
ENUM TelnetCmd (u8)
  EOR  = 239 (0xEF)   ; end of record, after IAC
  SE   = 240 (0xF0)
  IP   = 244 (0xF4)   ; Interrupt Process = the 3270 ATTN key
  SB   = 250 (0xFA)
  WILL = 251 (0xFB)
  WONT = 252 (0xFC)
  DO   = 253 (0xFD)
  DONT = 254 (0xFE)
  IAC  = 255 (0xFF)
END

ENUM TelnetOpt (u8)
  BINARY        = 0
  TIMING_MARK   = 6
  TERMINAL_TYPE = 24 (0x18)
  END_OF_RECORD = 25 (0x19)
  TN3270E       = 40 (0x28)
END

ENUM TermTypeSub (u8)
  IS   = 0
  SEND = 1
END
```

### 2.2 IAC parser (SDL)

The parser turns the raw byte stream into data bytes, record boundaries
(`EOR`) and negotiation events. It runs inside `getByte()`, which the
record reader calls.

```sdl
PROCESS IacParser;
  DCL verb u8, sb bytes;

  START; NEXTSTATE Data;

  STATE Data;
    INPUT byte(b) PROVIDED b = IAC;   NEXTSTATE HaveIAC;
    INPUT byte(b);                    OUTPUT data(b) TO Record; NEXTSTATE -;

  STATE HaveIAC;
    INPUT byte(IAC);                  OUTPUT data(0xFF) TO Record; NEXTSTATE Data;
    INPUT byte(b) PROVIDED b IN {DO, DONT, WILL, WONT};
                                      TASK verb := b; NEXTSTATE HaveVerb;
    INPUT byte(SB);                   TASK sb := <>; NEXTSTATE HaveSB;
    INPUT byte(EOR);                  OUTPUT eor TO Record; NEXTSTATE Data;
    INPUT byte(*);                    /* NOP, GA, AYT, ... ignored */
                                      NEXTSTATE Data;

  STATE HaveVerb;
    INPUT byte(opt);                  CALL OptionNegotiation(verb, opt);
                                      NEXTSTATE Data;

  STATE HaveSB;
    INPUT byte(IAC);                  NEXTSTATE HaveSBIAC;
    INPUT byte(b) PROVIDED len(sb) >= 4096;  OUTPUT fatal(SubnegTooLong); STOP;
    INPUT byte(b);                    TASK sb := sb || b; NEXTSTATE -;

  STATE HaveSBIAC;
    INPUT byte(IAC);                  TASK sb := sb || 0xFF;  /* same 4 KiB check */
                                      NEXTSTATE HaveSB;
    INPUT byte(SE);                   CALL Subnegotiation(sb); NEXTSTATE Data;
    INPUT byte(*);                    /* malformed: keep collecting */
                                      NEXTSTATE HaveSB;
ENDPROCESS;
```

### 2.3 Option negotiation (SDL)

Two tables hold the state: `local[opt]` (we agreed to perform it, WILL
sent) and `remote[opt]` (the host performs it, DO sent). The client
replies **only when an option's state really changes**. This is a light
form of RFC 1143 and prevents negotiation loops. Two exceptions always
reply: `DO TIMING-MARK` and requests for options we do not support.

`supportedLocal(opt)` is true for BINARY, END-OF-RECORD and
TERMINAL-TYPE, and for TN3270E unless `eRefused` is set.

```sdl
PROCEDURE OptionNegotiation(verb, opt);
  DECISION verb;
  (DO):
    DECISION;
      (opt = TIMING_MARK):           OUTPUT IAC WILL opt;     /* every time, never "on" */
      (supportedLocal(opt) AND NOT local[opt]):
                                     TASK local[opt] := TRUE; OUTPUT IAC WILL opt;
      (supportedLocal(opt)):         /* already on: silent */
      (ELSE):                        OUTPUT IAC WONT opt;     /* every time */
    ENDDECISION;
  (DONT):
    IF local[opt] THEN TASK local[opt] := FALSE; OUTPUT IAC WONT opt; FI;
    IF opt = TN3270E THEN TASK eRefused := TRUE, eActive := FALSE; FI;
  (WILL):
    DECISION;
      (opt IN {BINARY, END_OF_RECORD} AND NOT remote[opt]):
                                     TASK remote[opt] := TRUE; OUTPUT IAC DO opt;
      (opt IN {BINARY, END_OF_RECORD}): /* silent */
      (ELSE):                        OUTPUT IAC DONT opt;     /* every time */
    ENDDECISION;
  (WONT):
    IF remote[opt] THEN TASK remote[opt] := FALSE; OUTPUT IAC DONT opt; FI;
  ENDDECISION;
  OUTPUT changed;
ENDPROCEDURE;
```

### 2.4 Subnegotiations

```
STRUCT TerminalTypeSend           ; host -> client
  IAC SB 0x18 0x01 IAC SE
END

STRUCT TerminalTypeIs             ; client -> host
  IAC SB 0x18 0x00 <termType ASCII> IAC SE
END
```

`termType` defaults to `"IBM-3278-<model>-E"` (model 2..5, for example
`IBM-3278-2-E`). The same string is used for the TN3270E DEVICE-TYPE.
Sending TERMINAL-TYPE IS sets `ttSent := TRUE`.

```sdl
PROCEDURE Subnegotiation(sb);
  DECISION sb[0];
  (TERMINAL_TYPE):
    IF len(sb) >= 2 AND sb[1] = SEND THEN
      OUTPUT IAC SB 0x18 0x00 termType IAC SE; TASK ttSent := TRUE;
    FI;
  (TN3270E):  CALL TN3270E_Negotiation(sb[1..]);
  ENDDECISION;
  OUTPUT changed;
ENDPROCEDURE;
```

### 2.5 Negotiated mode

```
mode() :=
  "TN3270E"  if eActive
  "TN3270"   if ttSent AND local[EOR] AND remote[EOR]
                       AND local[BINARY] AND remote[BINARY]
  ""         otherwise (still negotiating)
```

The UI-visible connection state is one of `Disconnected`,
`Negotiating`, `TN3270` or `TN3270E`.

---

## 3. TN3270E (RFC 2355)

### 3.1 Constants

```
ENUM TeCode (u8)              ; subnegotiation verbs/objects
  ASSOCIATE   = 0
  CONNECT     = 1
  DEVICE_TYPE = 2
  FUNCTIONS   = 3
  IS          = 4
  REASON      = 5
  REJECT      = 6
  REQUEST     = 7
  SEND        = 8
END

ENUM TeFunction (u8)
  BIND_IMAGE    = 0
  DATA_STREAM   = 1
  RESPONSES     = 2
  SCS_CTL_CODES = 3
  SYSREQ        = 4
END
```

The client requests exactly `{BIND_IMAGE, RESPONSES}` = bytes `00 02`.
It never agrees to SYSREQ or to the printer functions.

### 3.2 Negotiation (SDL)

This runs on the client side. Each incoming TN3270E subnegotiation body
(after the `0x28` option byte) is one `INPUT`.

```sdl
PROCESS TN3270E_Negotiation;
  DCL funcRounds int := 0;

  STATE Any;    /* the machine is driven purely by the message type */

    INPUT sb(SEND, DEVICE_TYPE, ...);
      OUTPUT IAC SB 0x28 DEVICE_TYPE REQUEST <termType>
             [CONNECT <luName>]      /* only if an LU name is configured */
             IAC SE;
      NEXTSTATE -;

    INPUT sb(DEVICE_TYPE, IS, rest);
      /* rest = <devType> [0x01 <lu>]: split at the first 0x01 byte */
      TASK devType, lu := split(rest, CONNECT);
      OUTPUT IAC SB 0x28 FUNCTIONS REQUEST 00 02 IAC SE;
      NEXTSTATE -;

    INPUT sb(DEVICE_TYPE, REJECT, ...);
      CALL RefuseE; NEXTSTATE -;

    INPUT sb(FUNCTIONS, REQUEST, list);
      DECISION subset(list, {00,02});
      (TRUE):
        OUTPUT IAC SB 0x28 FUNCTIONS IS <list> IAC SE;
        CALL ActivateE(list);
      (FALSE):
        TASK funcRounds := funcRounds + 1;
        IF funcRounds > 3 THEN CALL RefuseE;
        ELSE OUTPUT IAC SB 0x28 FUNCTIONS REQUEST <list ∩ {00,02}> IAC SE;
        FI;
      ENDDECISION;
      NEXTSTATE -;

    INPUT sb(FUNCTIONS, IS, list);
      IF subset(list, {00,02}) THEN CALL ActivateE(list); ELSE CALL RefuseE; FI;
      NEXTSTATE -;
ENDPROCESS;

PROCEDURE ActivateE(list);
  TASK eActive := TRUE, functions := list;
ENDPROCEDURE;

PROCEDURE RefuseE;
  TASK eRefused := TRUE, eActive := FALSE, local[TN3270E] := FALSE;
  OUTPUT IAC WONT TN3270E;
  /* the host is expected to continue with TERMINAL-TYPE/EOR/BINARY */
ENDPROCEDURE;
```

Any 0xFF byte inside a FUNCTIONS list is sent doubled. In practice the
list never contains 0xFF.

A typical successful exchange:

```
host: IAC DO TN3270E
us:   IAC WILL TN3270E
host: IAC SB TN3270E SEND DEVICE-TYPE IAC SE
us:   IAC SB TN3270E DEVICE-TYPE REQUEST "IBM-3278-2-E" IAC SE
host: IAC SB TN3270E DEVICE-TYPE IS "IBM-3278-2-E" CONNECT "LU01" IAC SE
us:   IAC SB TN3270E FUNCTIONS REQUEST 00 02 IAC SE
host: IAC SB TN3270E FUNCTIONS IS 00 02 IAC SE        -> eActive
```

Fallback to classic TN3270:

```
host: IAC DO TN3270E          us: IAC WILL TN3270E
host: IAC SB TN3270E DEVICE-TYPE REJECT REASON ... IAC SE
us:   IAC WONT TN3270E
host: IAC DO TERMINAL-TYPE    us: IAC WILL TERMINAL-TYPE
host: IAC SB TERMINAL-TYPE SEND IAC SE
us:   IAC SB TERMINAL-TYPE IS "IBM-3278-2-E" IAC SE
host: IAC DO EOR / IAC WILL EOR / IAC DO BINARY / IAC WILL BINARY
us:   IAC WILL EOR / IAC DO EOR / IAC WILL BINARY / IAC DO BINARY
```

### 3.3 Record framing

```
STRUCT Record                     ; one 3270 record on the wire
  bytes[*]  payload               ; every 0xFF doubled to FF FF
  u8        0xFF                  ; IAC
  u8        0xEF                  ; EOR
END
```

**Reading.** Collect data bytes until EOR. Empty records are skipped.

**Writing.** Write the header (if TN3270E) and the data, doubling every
0xFF in **both**, then append `IAC EOR`.

### 3.4 TN3270E header

When `eActive` is set, every record in both directions starts with:

```
STRUCT TN3270E_Header (5)
  +0 u8     data_type       ; ENUM DataType
  +1 u8     request_flag    ; client always sends 0
  +2 u8     response_flag   ; ENUM ResponseFlag (host->client)
                            ; or positive/negative (in RESPONSE)
  +3 u16be  seq_number
END

ENUM DataType (u8)
  3270_DATA   = 0x00
  SCS_DATA    = 0x01
  RESPONSE    = 0x02
  BIND_IMAGE  = 0x03
  UNBIND      = 0x04
  NVT_DATA    = 0x05
  REQUEST     = 0x06
  SSCP_LU     = 0x07
  PRINT_EOJ   = 0x08
END

ENUM ResponseFlag (u8)          ; in host 3270-DATA headers
  NO_RESPONSE     = 0x00
  ERROR_RESPONSE  = 0x01
  ALWAYS_RESPONSE = 0x02
END
```

**Client-sent records.** `data_type` is `3270_DATA`, or `SSCP_LU` while
in SSCP-LU mode. `request_flag` and `response_flag` are 0. `seq_number`
is a per-session counter that starts at **0** and goes up by 1 for each
record the client sends (wrapping at 16 bits).

**RESPONSE messages** do not use the client counter. They echo the
host's sequence number:

```
STRUCT TN3270E_Response (6 + framing)
  +0 u8     0x02            ; RESPONSE
  +1 u8     0x00
  +2 u8     flag            ; 0x00 positive, 0x01 negative
  +3 u16be  seq             ; = the host record's seq_number
  +5 u8     code            ; positive: 0x00 DEVICE-END
                            ; negative: 0x00 COMMAND-REJECT
END
```

A RESPONSE is sent only when the RESPONSES function was agreed:

| host response_flag | processing result | client sends |
|---|---|---|
| ALWAYS_RESPONSE | ok | positive, code 00 |
| ALWAYS_RESPONSE | failed (unknown command) | negative, code 00 |
| ERROR_RESPONSE | failed | negative, code 00 |
| anything else | any | nothing |

"Failed" means only an **unknown 3270 command byte**. Order-level errors
(a bad SBA, for example) still count as ok.

**ATTN** is sent as the bare telnet sequence `IAC IP` (`FF F4`), not as
a record.

---

## 4. Record dispatch

```pluscal
procedure ProcessRecord(rec, eMode)
begin
P0: if ~eMode then call Process3270(rec); return; end if;
P1: if Len(rec) < 5 then return; end if;          \* header only: ignore
    dataType := rec[0]; respFlag := rec[2];
    seq := rec[3] * 256 + rec[4]; data := rec[5..];
P2: if dataType = 0x00 then                        \* 3270-DATA
      sscp := FALSE;
      ok := Process3270(data);
      if HasFunction(RESPONSES) then
        if respFlag = ALWAYS /\ ok then SendResponse(TRUE, seq, 0x00);
        elsif respFlag \in {ALWAYS, ERROR} /\ ~ok then
          SendResponse(FALSE, seq, 0x00);
        end if;
      end if;
    elsif dataType = 0x07 then WriteSSCP(data);   \* §9.3
    elsif dataType = 0x03 then Bind(data);        \* §9.1
    elsif dataType = 0x04 then Unbind();          \* §9.2
    else skip;              \* SCS, NVT, RESPONSE, REQUEST, PRINT-EOJ
    end if;
end procedure
```

---

## 5. 3270 commands

Each command has a local (channel) code and an SNA code. Accept both,
and normalise to the local code.

```
ENUM Command (u8)          local   SNA
  W    Write                0xF1   0x01
  EW   Erase/Write          0xF5   0x05
  EWA  Erase/Write Alt.     0x7E   0x0D
  EAU  Erase All Unprot.    0x6F   0x0F
  RB   Read Buffer          0xF2   0x02
  RM   Read Modified        0xF6   0x06
  RMA  Read Modified All    0x6E   0x0E
  WSF  Write Struct. Field  0xF3   0x11
END
```

```pluscal
procedure Process3270(data)      \* returns ok
begin
C0: if Len(data) = 0 then return TRUE; end if;
C1: case Norm(data[0]) of
      W   -> Write(data[1..]);
      EW  -> Erase(alt := FALSE); Write(data[1..]);
      EWA -> Erase(alt := TRUE);  Write(data[1..]);
      EAU -> EraseAllUnprotected();
      RB  -> Send(ReadBuffer(pendingAID));
      RM  -> Send(ReadModified(pendingAID, all := FALSE));
      RMA -> Send(ReadModified(pendingAID, all := TRUE));
      WSF -> WriteStructuredField(data[1..]);
      other -> lastHostError := "unknown command"; return FALSE;
    end case;
    return TRUE;
end procedure
```

`pendingAID` is the AID of the last inbound sent by the operator. It is
`0x60` (no AID) after a keyboard restore.

**Erase(alt)** sets the current size to the default size (alt = FALSE)
or the alternate size (alt = TRUE), fills every cell with null and no
attributes, removes all fields and puts the cursor at 0.

**EraseAllUnprotected** nulls every unprotected data position (and
clears its character attributes) and resets the MDT of every
unprotected field. The cursor goes to the Home position (§8.4) and the
keyboard is restored (§11). On an unformatted screen the whole buffer
is cleared instead, with the cursor at 0.

---

## 6. Write and the WCC

### 6.1 Write Control Character

```
BITS WCC (u8)
  0x80  (ignored)
  0x40  RESET            ; reset reply mode to field mode (§10.4)
  0x20  (ignored)        ; printout format bits
  0x10  (ignored)
  0x08  START_PRINTER    ; ignored: no printer
  0x04  ALARM            ; sound the alarm (alarms counter += 1)
  0x02  KEYBOARD_RESTORE ; unlock the keyboard, clear pending AID
  0x01  RESET_MDT        ; clear every field's MDT before the orders
END
```

### 6.2 Write (PlusCal)

```pluscal
procedure Write(d)
begin
W0: awaitingFirst := FALSE;
W1: if Len(d) = 0 then HostWroteWithoutRestore(); return; end if;
W2: wcc := d[0];
    if wcc & 0x40 then replyMode := FIELD; replyAttrs := <<>>; end if;
    if wcc & 0x01 then ResetAllMDT(); end if;
W3: Orders(d[1..]);                \* §7: may stop early, never aborts
W4: if wcc & 0x04 then alarms := alarms + 1; end if;
    if wcc & 0x02 then RestoreKeyboard();
    else HostWroteWithoutRestore(); end if;
end procedure

procedure RestoreKeyboard()
begin
  pendingAID := 0x60; lockSystem := FALSE; lockClock := FALSE;
  awaitingFirst := FALSE;
  \* operator errors (opErr) remain until the Reset key
end procedure

procedure HostWroteWithoutRestore()
begin
  \* The host answered but keeps the keyboard: X CLOCK becomes X SYSTEM.
  if lockClock then lockClock := FALSE; lockSystem := TRUE; end if;
end procedure
```

Writing starts at the **current cursor address** (0 after an erase). The
cursor itself moves only with the IC order.

---

## 7. Orders

### 7.1 Order codes and layouts

```
STRUCT PT  (1)   0x05                                ; Program Tab
STRUCT GE  (2)   0x08 u8 char                        ; Graphic Escape
STRUCT SBA (3)   0x11 Addr                           ; Set Buffer Address
STRUCT EUA (3)   0x12 Addr                           ; Erase Unprot. to Address
STRUCT IC  (1)   0x13                                ; Insert Cursor
STRUCT SF  (2)   0x1D u8 fa                          ; Start Field
STRUCT SA  (3)   0x28 u8 type u8 value               ; Set Attribute
STRUCT SFE (2+2n) 0x29 u8 n { u8 type u8 value }*n   ; Start Field Extended
STRUCT MF  (2+2n) 0x2C u8 n { u8 type u8 value }*n   ; Modify Field
STRUCT RA  (4|5) 0x3C Addr u8 char                   ; Repeat to Address
                 | 0x3C Addr 0x08 u8 char            ;   (char via GE)
```

Every other byte is a data character. It is stored as it is, including
control codes such as NUL 0x00, DUP 0x1C, FM 0x1E and NL 0x15.

### 7.2 Buffer address

```
STRUCT Addr (2)  u8 b1, u8 b2
  decode:
    if (b1 & 0xC0) == 0x00:          ; 14-bit binary
        addr = (b1 & 0x3F) << 8 | b2
    else:                            ; 12-bit coded (6 bits per byte;
        addr = (b1 & 0x3F) << 6 | (b2 & 0x3F)   ; top 2 bits ignored)
  encode (inbound):
    if N <= 4096:  [ codeTable[(addr>>6)&0x3F], codeTable[addr&0x3F] ]
    else:          [ (addr>>8)&0x3F, addr&0xFF ]      ; 14-bit
END
```

Every supported model has N ≤ 4096 (the largest is 27×132 = 3564), so
inbound addresses are always 12-bit coded. 16-bit addressing is never
enabled.

The 6-bit **graphic conversion table** `codeTable[0..63]` is used for
12-bit addresses and for field attributes in inbound data:

```
      +0 +1 +2 +3 +4 +5 +6 +7
00:   40 C1 C2 C3 C4 C5 C6 C7
08:   C8 C9 4A 4B 4C 4D 4E 4F
10:   50 D1 D2 D3 D4 D5 D6 D7
18:   D8 D9 5A 5B 5C 5D 5E 5F
20:   60 61 E2 E3 E4 E5 E6 E7
28:   E8 E9 6A 6B 6C 6D 6E 6F
30:   F0 F1 F2 F3 F4 F5 F6 F7
38:   F8 F9 7A 7B 7C 7D 7E 7F
```

Examples (24×80): address 0 → `40 40`. Address 80 (row 1, column 0) →
`C1 50`. Address 1919 (the last cell) → `5D 7F`.

### 7.3 Field attribute byte

```
BITS FieldAttribute (u8)          ; stored as its low 6 bits
  0xC0  graphic-conversion bits   ; ignored on input, regenerated by
                                  ; codeTable on output
  0x20  PROTECTED
  0x10  NUMERIC                   ; PROTECTED|NUMERIC = autoskip
  0x0C  DISPLAY:  0x00 normal, not detectable
                  0x04 normal, selector-pen detectable
                  0x08 intensified, detectable
                  0x0C non-display
  0x02  (reserved)
  0x01  MDT (modified data tag)
END
```

### 7.4 Extended attribute types and values

```
ENUM XAType (u8)
  ALL        = 0x00   ; SA only: reset all character attributes
  HIGHLIGHT  = 0x41
  FOREGROUND = 0x42
  CHARSET    = 0x43
  BACKGROUND = 0x45
  TRANSPARENCY = 0x46 ; accepted, ignored
  BASIC_3270 = 0xC0   ; SFE/MF: the field attribute itself
END

ENUM Highlight (u8)  DEFAULT=00 NORMAL=F0 BLINK=F1 REVERSE=F2
                     UNDERSCORE=F4 INTENSIFY=F8
ENUM Color (u8)      DEFAULT=00 BLUE=F1 RED=F2 PINK=F3 GREEN=F4
                     TURQUOISE=F5 YELLOW=F6 WHITE=F7
ENUM CharSet (u8)    DEFAULT=00 GE=F1   ; APL / graphic escape set
```

Unknown attribute types are silently ignored.

### 7.5 Presentation space data model

```
STRUCT ExtAttr { fg u8, bg u8, highlight u8, charset u8 }  ; 0 = default

STRUCT Cell
  ch    u8        ; EBCDIC data (unused when isFA)
  isFA  bool
  fa    u8        ; low 6 bits of the field attribute, when isFA
  ext   ExtAttr   ; isFA: the field's extended attributes (SFE/MF)
                  ; else: the character's own attributes (SA/GE)
END

STRUCT Screen
  defRows, defCols   ; default size (always 24x80 unless BIND says else)
  altRows, altCols   ; alternate size (the model's largest)
  rows, cols         ; current size
  alt   bool         ; alternate size in effect
  cells Cell[rows*cols]
  cursor int
END
```

| Model | Default | Alternate | Terminal type |
|---|---|---|---|
| 2 | 24×80 | 24×80 | IBM-3278-2-E |
| 3 | 24×80 | 32×80 | IBM-3278-3-E |
| 4 | 24×80 | 43×80 | IBM-3278-4-E |
| 5 | 24×80 | 27×132 | IBM-3278-5-E |

**Effective attributes of a data cell.** Each attribute of the cell's
own `ext` is used where it is non-zero. Otherwise the value comes from
the governing field's `ext`.

### 7.6 Order interpreter (PlusCal)

`cur` is the current SA character attribute set. `lastCmd` and
`lastZpt` implement the 3274 Program Tab null-fill rule (§7.7).

```pluscal
procedure Orders(d)
variables addr = cursor, cur = [all |-> 0], lastCmd = TRUE,
          lastZpt = FALSE, i = 0;
begin
L:  while i < Len(d) do
      b := d[i];
      \* need(k): k more bytes exist after i; otherwise END THE WRITE
      if b = SF then
        need(1); PutFA(addr, d[i+1], ext := NONE); addr := addr+1; i := i+1;
        lastCmd, lastZpt := TRUE, FALSE;
      elsif b = SFE then
        need(1); n := d[i+1]; i := i+1; need(2*n);
        fa := 0; ext := NONE;
        for k in 0..n-1 do
          (t, v) := (d[i+1+2k], d[i+2+2k]);
          if t = 0xC0 then fa := v; else ext.set(t, v); end if;
        end for;
        i := i + 2n; PutFA(addr, fa, ext); addr := addr+1;
        lastCmd, lastZpt := TRUE, FALSE;
      elsif b = SBA then
        need(2); a := Decode(d[i+1], d[i+2]); i := i+2;
        if a >= N then lastHostError := "SBA outside"; return; end if;
        addr := a; lastCmd, lastZpt := TRUE, FALSE;
      elsif b = SA then
        need(2); (t, v) := (d[i+1], d[i+2]); i := i+2;
        if t = 0x00 then cur := NONE; else cur.set(t, v); end if;
        lastCmd, lastZpt := TRUE, FALSE;
      elsif b = MF then
        need(1); n := d[i+1]; i := i+1; need(2*n);
        if cells[addr].isFA then          \* else ignored, addr unchanged
          for each pair (t, v):
            if t = 0xC0 then cells[addr].fa := v & 0x3F;
            else cells[addr].ext.set(t, v); end if;
          addr := addr + 1;
        end if;
        i := i + 2n; lastCmd, lastZpt := TRUE, FALSE;
      elsif b = IC then
        cursor := addr; lastCmd, lastZpt := TRUE, FALSE;
      elsif b = PT then
        (addr, lastZpt) := ProgramTab(addr, lastCmd, lastZpt);
        lastCmd := TRUE;
      elsif b = RA then
        need(3); stop := Decode(d[i+1], d[i+2]); i := i+2;
        ch := d[i+1]; e := cur; i := i+1;
        if ch = GE then need(1); i := i+1; ch := d[i]; e.charset := 0xF1; end if;
        if stop >= N then lastHostError := "RA outside"; return; end if;
        repeat                            \* do-while: stop = addr fills all N
          PutChar(addr, ch, e); addr := addr+1;
        until addr = stop;
        lastCmd, lastZpt := TRUE, FALSE;
      elsif b = EUA then
        need(2); stop := Decode(d[i+1], d[i+2]); i := i+2;
        if stop >= N then lastHostError := "EUA outside"; return; end if;
        EraseUnprotectedTo(addr, stop); addr := stop;
        lastCmd, lastZpt := TRUE, FALSE;
      elsif b = GE then
        need(1); i := i+1; e := cur; e.charset := 0xF1;
        PutChar(addr, d[i], e); addr := addr+1; lastCmd := FALSE;
      else                                \* data byte
        PutChar(addr, b, cur); addr := addr+1; lastCmd := FALSE;
      end if;
      i := i + 1;
    end while;
end procedure
```

- **PutChar(a, ch, ext)** replaces the whole cell. If `a` was a field
  attribute, that field disappears, as on a 3274.
- **PutFA(a, fa, ext)** sets `cells[a] := {isFA, fa & 0x3F, ext}`.
- **EraseUnprotectedTo(a, stop)** walks from `a` up to, but not
  including, `stop`, wrapping. It tracks the governing FA and nulls
  each data cell that is unprotected (or every data cell on an
  unformatted screen), clearing its `ext`. `stop = a` means the whole
  buffer.

### 7.7 Program Tab (PlusCal)

```pluscal
procedure ProgramTab(addr, lastCmd, lastZpt)   \* returns (addr', lastZpt')
begin
T0: if cells[addr].isFA /\ ~Protected(cells[addr].fa) then
      return (addr+1, FALSE);                  \* just step past it
    end if;
T1: next := NextUnprotected(addr);             \* §8.2; 0 if none
    if next < addr then next := 0; end if;     \* never wrap: stop at 0
T2: if lastCmd /\ ~lastZpt then return (next, FALSE); end if;
T3: \* PT after data (or after a PT that wrapped to 0):
    \* null the rest of the current field
    repeat
      cells[addr].ch := 0x00; cells[addr].ext := NONE;
      addr := addr + 1;
    until addr = 0 \/ cells[addr].isFA;
    return (next, next = 0);
end procedure
```

---

## 8. Field navigation

### 8.1 Basic queries

```
formatted()      := ∃ i: cells[i].isFA
fieldStart(a)    := the first p walking backwards from a (wrapping,
                    a itself included) with cells[p].isFA; -1 if none
fieldFA(a)       := cells[fieldStart(a)].fa
protectedAt(a)   := cells[a].isFA OR (formatted AND fieldFA(a) & 0x20)
                    ; on an unformatted screen nothing is protected
fieldEnd(a)      := the last data position before the next FA after a
                    (wrapping); N-1 on an unformatted screen
autoskip(fa)     := (fa & 0x30) == 0x30
nondisplay(fa)   := (fa & 0x0C) == 0x0C
detectable(fa)   := (fa & 0x0C) IN {0x04, 0x08}
```

### 8.2 Next unprotected (Tab)

```pluscal
procedure NextUnprotected(a)
begin
  next := a;
  loop
    p := next; next := next + 1;
    \* an unprotected FA counts only if it is not followed directly by
    \* another FA (zero-length fields are skipped, as on a 3274)
    if cells[p].isFA /\ ~Protected(cells[p].fa) /\ ~cells[next].isFA then
      return next;                      \* first data position
    end if;
    if next = a then return 0; end if;
  end loop;
end procedure
```

The FA at `a` itself is considered first.

### 8.3 Previous unprotected (Back Tab)

```pluscal
procedure PrevUnprotected(a)
begin
  p := a - 1;
  if cells[p].isFA then p := p - 1; end if;  \* cursor at a field's 1st pos
  start := p;
  loop
    n := p + 1;
    if cells[p].isFA /\ ~Protected(cells[p].fa) /\ ~cells[n].isFA then
      return n;
    end if;
    p := p - 1;
    if p = start then return 0; end if;
  end loop;
end procedure
```

This goes to the start of the current unprotected field when the cursor
is inside it past its first position. Otherwise it goes to the start of
the previous unprotected field.

### 8.4 Home

```
home() := 0                         if not formatted
          NextUnprotected(N-1)      otherwise
```

---

## 9. BIND, UNBIND and SSCP-LU (TN3270E only)

### 9.1 BIND image

```
STRUCT BindRU (≥ 25)
  +0  u8 0x31          ; BIND request code; otherwise ignore sizes
  ...
  +20 u8 defaultRows
  +21 u8 defaultCols
  +22 u8 altRows
  +23 u8 altCols
  +24 u8 psSizeFlags
END
```

| psSizeFlags | default | alternate |
|---|---|---|
| 0x00, 0x02 | 24×80 | 24×80 |
| 0x03 | 24×80 | model maximum |
| 0x7E | rows/cols at +20/+21 | same as default |
| 0x7F | +20/+21 | +22/+23 |
| other | sizes unchanged | |

The BIND procedure:

1. Set `sscp := FALSE`, `bound := TRUE` and restore the keyboard. This
   happens **always**, even when the size fields are unusable.
2. If the RU is shorter than 25 bytes or `ru[0] ≠ 0x31`, stop.
3. Compute both sizes from the table above.
4. If either size is zero, or larger than the model maximum (rows >
   maxRows or cols > maxCols), keep the old sizes.
5. Otherwise store them. The **current** screen is not resized; the new
   sizes apply at the next Erase/Write (Alternate).

### 9.2 UNBIND

Set `bound := FALSE`. The default size becomes 24×80 and the alternate
size becomes the model maximum. The keyboard is restored. The screen
contents stay until the host writes again.

### 9.3 SSCP-LU data (USS messages before a BIND)

```pluscal
procedure WriteSSCP(d)
begin
  sscp := TRUE; awaitingFirst := FALSE; a := cursor;
  for i in 0..Len(d)-1 do
    case d[i] of
      0x15 (NL) -> row := a / cols;              \* null to end of row
                   while a / cols = row do
                     PutChar(a, 0x00); a := a+1;
                     if a = 0 then break; end if;
                   end while;
      SBA       -> i := i + 2;                    \* address ignored
      SF        -> i := i + 1; PutChar(a, 0x40); a := a+1;
      SFE       -> i := i + 1 + 2*d[i+1]; PutChar(a, 0x40); a := a+1;
      IC        -> skip;
      other     -> PutChar(a, d[i]); a := a+1;
    end case;
  end for;
  cursor := a; sscpStart := a;
  RestoreKeyboard();
end procedure
```

In SSCP-LU mode all inbound goes out with data type `SSCP_LU` (0x07).
A 3270-DATA record from the host ends SSCP-LU mode. So does a BIND.

---

## 10. Inbound data (terminal to host)

### 10.1 AID codes

```
ENUM AID (u8)
  NONE        = 0x60     ENTER   = 0x7D     CLEAR = 0x6D
  PA1 = 0x6C  PA2 = 0x6E PA3 = 0x6B         SYSREQ = 0xF0
  SELECT_PEN  = 0x7E     STRUCTURED_FIELD (Query Reply) = 0x88
  PF1..PF12   = F1 F2 F3 F4 F5 F6 F7 F8 F9 7A 7B 7C
  PF13..PF24  = C1 C2 C3 C4 C5 C6 C7 C8 C9 4A 4B 4C
END
```

**Short-read AIDs** are PA1, PA2, PA3, CLEAR and SYSREQ. Their Read
Modified reply is the AID byte alone.

### 10.2 Read Modified / Read Modified All

```
STRUCT ReadModifiedReply
  u8   aid
  Addr cursor                         ; omitted for a short read
  { u8 0x11 (SBA)  Addr firstDataPos  ; one block per field with MDT set
    Char* }*                          ; nulls suppressed
END
```

```pluscal
procedure ReadModified(aid, all)
begin
R0: if sscp then return ReadSSCP(); end if;
R1: out := <<aid>>;
    if ~all /\ aid \in SHORT_READ then return out; end if;
R2: out := out \o EncodeAddr(cursor);
R3: if ~formatted then
      for a in 0..N-1 do if cells[a].ch # 0 then EmitChar(a); end if; end for;
      return out;                    \* no SBA on an unformatted screen
    end if;
R4: \* visit each field exactly once, starting at the first FA
    first := NextFA(N-1); a := first;
    loop
      if cells[a].isFA /\ (cells[a].fa & 0x01) then
        p := a + 1;
        out := out \o <<0x11>> \o EncodeAddr(p);
        while ~cells[p].isFA do
          if cells[p].ch # 0 then EmitChar(p); end if;
          p := p + 1;
        end while;
      end if;
      a := NextFA(a);
      if a = first then return out; end if;
    end loop;
end procedure
```

`NextFA(a)` is the next FA after `a`, wrapping. It returns `a` itself
when `a` is the only FA.

### 10.3 Read Buffer

```
STRUCT ReadBufferReply
  u8   aid                ; the pending AID (0x60 if none)
  Addr cursor
  { FieldOrder | Char }[N] ; every position, nulls included
END
```

**FieldOrder** depends on the reply mode:

- Field mode: `1D codeTable[fa]`.
- Extended field mode and character mode: `29 n C0 codeTable[fa]
  {type value}*`. The pairs list every non-zero field attribute in the
  order highlight (41), foreground (42), charset (43), background (45).

The FA always travels graphic-converted through `codeTable`.

### 10.4 Reply modes and EmitChar

```
ENUM ReplyMode (u8)  FIELD = 0x00  EXTENDED_FIELD = 0x01  CHARACTER = 0x02
```

```pluscal
procedure EmitChar(a)          \* uses inbound-local state sa (all zero)
begin
  c := cells[a];
  if replyMode = CHARACTER then
    for typ in replyAttrs do
      if typ = 0x43 then continue; end if;   \* charset travels as GE
      if c.ext[typ] # sa[typ] then
        out := out \o <<0x28, typ, c.ext[typ]>>;   \* SA order
        sa[typ] := c.ext[typ];
      end if;
    end for;
  end if;
  if c.ext.charset = 0xF1 then out := out \o <<0x08>>; end if;  \* GE
  out := out \o <<c.ch>>;
end procedure
```

`sa` starts at all-default for each inbound record. The reply mode is
reset to FIELD by a WCC with bit 0x40 and by the Erase/Reset structured
field.

### 10.5 SSCP-LU inbound

`ReadSSCP()` returns every non-null character from `sscpStart` to the
end of the buffer. It has **no AID and no cursor address**.

---

## 11. Write Structured Field

```
STRUCT StructuredField
  +0 u16be length       ; includes itself; 0 = to the end of the record
  +2 u8    id
  +3 bytes[length-3] body
END
```

The WSF body is a sequence of structured fields. If `length` is less
than 3 or longer than the remaining data, set `lastHostError` and stop.

| ID | Name | Body | Action |
|---|---|---|---|
| 0x01 | Read Partition | `pid u8, type u8, [reqType u8, list...]` | see below |
| 0x03 | Erase/Reset | `flags u8` (0x80 = alternate) | Erase(alt); reply mode := FIELD |
| 0x09 | Set Reply Mode | `pid u8, mode u8, attrTypes...` | if mode ≤ 2: replyMode := mode, replyAttrs := attrTypes |
| 0x40 | Outbound 3270DS | `pid u8, cmd u8, data...` | only W/EW/EWA/EAU: Process3270(cmd ‖ data) |
| other | | | ignored |

Erase/Reset does **not** restore the keyboard.

**Read Partition:**

```pluscal
procedure ReadPartition(d)
begin
  if Len(d) < 2 then return; end if;
  pid := d[0]; typ := d[1];
  if pid = 0xFF then
    if typ = 0x02 then Send(QueryReply(all := TRUE));             \* Query
    elsif typ = 0x03 then                                         \* Query List
      if Len(d) >= 3 /\ (d[2] & 0xC0) = 0 then
        Send(QueryReply(list := d[3..], all := FALSE));
      else Send(QueryReply(all := TRUE)); end if;  \* 0x40 equiv / 0x80 all
    end if;
    return;
  end if;
  \* partition 0: typ is a read command (local or SNA code)
  case Norm(typ) of
    RB  -> Send(ReadBuffer(pendingAID));
    RM  -> Send(ReadModified(pendingAID, FALSE));
    RMA -> Send(ReadModified(pendingAID, TRUE));
  end case;
end procedure
```

---

## 12. Query Reply

### 12.1 Layout

```
STRUCT QueryReplyRecord
  u8 0x88                           ; AID: structured field
  { u16be len ; = 4 + len(body)
    u8    0x81                      ; Query Reply
    u8    code
    bytes body }*
END
```

Replies are sent in this fixed order. A Query List gets the Summary
plus only the requested codes from this set.

```
ENUM QCode  SUMMARY=80 USABLE_AREA=81 CHAR_SETS=85 COLOR=86
            HIGHLIGHT=87 REPLY_MODES=88 IMPLICIT_PARTITION=A6
```

### 12.2 Bodies

`R` and `C` are the model's maximum rows and columns.

```
SUMMARY  body: 80 81 85 86 87 88 A6

USABLE_AREA body (19 bytes):
  +0  u8    0x01       ; 12/14-bit addressing allowed
  +1  u8    0x00       ; no special features
  +2  u16be C          ; width in cells
  +4  u16be R          ; height in cells
  +6  u8    0x01       ; units: millimetres
  +7  u32be 0x000A02E5 ; Xr = 10/741 mm per pel
  +11 u32be 0x0002006F ; Yr = 2/111 mm per pel
  +15 u8    0x09       ; cell width (pels)
  +16 u8    0x0C       ; cell height (pels)
  +17 u16be R*C        ; buffer size

CHAR_SETS body (23 bytes):
  82 00                ; flags: GE supported, CGCSGIDs present
  09 0C                ; default cell width/height
  00 00 00 00          ; no loadable PS formats
  07                   ; descriptor length
  00 10 00 <CGCSGID u32be>        ; set 0: base, LCID 00
  01 00 F1 03 C3 01 36            ; set 1: APL/GE, LCID F1, 963/310

COLOR body: 00 08  00 F4  F1 F1 F2 F2 F3 F3 F4 F4 F5 F5 F6 F6 F7 F7
            ; flags, 8 pairs: default->green, then the 7 colours

HIGHLIGHT body: 05  00 F0  F1 F1  F2 F2  F4 F4  F8 F8

REPLY_MODES body: 00 01 02

IMPLICIT_PARTITION body (13 bytes):
  00 00 0B 01 00  <80 u16be> <24 u16be> <C u16be> <R u16be>
```

**CGCSGID** is `GCSGID << 16 | CPGID`. GCSGID is 697 (0x02B9) for the
Latin-1 pages and 959 (0x03BF) for CP870. CPGID is the code page
number. An unknown code page is reported as 37.

### 12.3 Test vector: model 2, CP037, full Query

```
88
00 0B 81 80 80 81 85 86 87 88 A6
00 17 81 81 01 00 00 50 00 18 01 00 0A 02 E5 00 02 00 6F 09 0C 07 80
00 1B 81 85 82 00 09 0C 00 00 00 00 07 00 10 00 02 B9 00 25
            01 00 F1 03 C3 01 36
00 16 81 86 00 08 00 F4 F1 F1 F2 F2 F3 F3 F4 F4 F5 F5 F6 F6 F7 F7
00 0F 81 87 05 00 F0 F1 F1 F2 F2 F4 F4 F8 F8
00 07 81 88 00 01 02
00 11 81 A6 00 00 0B 01 00 00 50 00 18 00 50 00 18
FF EF
```

In TN3270E mode the record is preceded by `00 00 00 ss ss`.

---

## 13. The operator model (keyboard)

### 13.1 Keyboard lock state

The lock has two parts. **Host locks** are `awaitingFirst`, `lockClock`
and `lockSystem`. The **operator error** is `opErr`, which only the
Reset key clears. The OIA shows a single reason, chosen by priority:

```
lockReason() :=
  opErr                  if opErr ≠ NONE
  NOT_CONNECTED          if the connection state is Disconnected
  CLOCK                  if lockClock
  SYSTEM                 if lockSystem OR awaitingFirst
  NONE                   otherwise

inputAllowed() := lockReason() = NONE
```

```
ENUM LockReason
  NONE
  NOT_CONNECTED  ; X -[]   (no session)
  SYSTEM         ; X SYSTEM (host holds the keyboard)
  CLOCK          ; X ( )   waiting for the host after an AID
  WRONG_PLACE    ; X <-S-> input on an FA or in a protected field
  NUMERIC        ; X NUM   non-numeric in a numeric field
  TOO_MUCH       ; X S>    insert into a full field
  MINUS_FUNCTION ; X -f    function not available
END
```

**Host-lock machine (SDL):**

```sdl
PROCESS HostLock;
  START; TASK awaitingFirst := TRUE; NEXTSTATE XSystemInitial;

  STATE XSystemInitial;          /* connected, no host output yet */
    INPUT hostWrite(restore);    TASK awaitingFirst := FALSE; NEXTSTATE Unlocked;
    INPUT hostWrite(noRestore);  TASK awaitingFirst := FALSE; NEXTSTATE Unlocked;
    INPUT eau, bind, unbind, sscpData; NEXTSTATE Unlocked;
    INPUT resetKey;              NEXTSTATE -;   /* Reset does not clear it */

  STATE Unlocked;
    INPUT aidKey;                TASK lockClock := TRUE; NEXTSTATE XClock;
    INPUT hostWrite(*);          NEXTSTATE -;   /* stays unlocked */

  STATE XClock;
    INPUT hostWrite(restore), eau, bind, unbind, sscpData;
                                 NEXTSTATE Unlocked;
    INPUT hostWrite(noRestore);  TASK lockClock := FALSE, lockSystem := TRUE;
                                 NEXTSTATE XSystem;
    INPUT resetKey;              NEXTSTATE -;   /* the host still owes a reply */

  STATE XSystem;
    INPUT hostWrite(restore), eau, bind, unbind, sscpData;
                                 NEXTSTATE Unlocked;
    INPUT resetKey;              TASK lockSystem := FALSE; NEXTSTATE Unlocked;
ENDPROCESS;
```

Here `hostWrite` is a Write, EW or EWA. Note that an EW/EWA with no WCC
byte at all also clears `awaitingFirst`.

**Operator errors** are set by keyboard actions (below). `Reset` clears
them: `opErr := NONE`, `insert := FALSE`, `lockSystem := FALSE`.

### 13.2 TypeChar(r)

`r` is a Unicode character.

```pluscal
procedure TypeChar(r)
begin
  if ~inputAllowed() \/ r < 0x20 then return FALSE; end if;
  e := ToEBCDIC(r);
  if ToUnicode(e) # r then return FALSE; end if;     \* not in code page
  if formatted /\ ~protectedAt(cursor) /\ Numeric(fieldFA(cursor))
     /\ r \notin {'0'..'9', '.', '-'} then
    opErr := NUMERIC; return FALSE;
  end if;
  return TypeEBCDIC(e);
end procedure

procedure TypeEBCDIC(e)          \* shared by TypeChar, Dup, FieldMark
begin
  a := cursor;
  if protectedAt(a) then opErr := WRONG_PLACE; return FALSE; end if;
  if insert then
    end := fieldEnd(a); null := -1;
    for p := a step +1 do                       \* first null in [a..end]
      if cells[p].ch = 0 then null := p; break; end if;
      if p = end then break; end if;
    end for;
    if null < 0 then opErr := TOO_MUCH; return FALSE; end if;
    for p := null down to a+1 do cells[p] := cells[p-1] (ch, ext); end for;
  end if;
  cells[a].ch := e; cells[a].ext := NONE; setMDT(a);
  n := a + 1;
  if cells[n].isFA /\ autoskip(cells[n].fa) then
    n := NextUnprotected(n);                    \* skip to the next input field
  else
    while cells[n].isFA do n := n + 1; end while;   \* step over FAs (bounded by N)
  end if;
  cursor := n; return TRUE;
end procedure
```

`setMDT(a)` sets 0x01 in the FA governing `a`. It does nothing on an
unformatted screen.

### 13.3 Key(name)

Every key except Attn and Reset requires `inputAllowed()`. Otherwise
the key is ignored and returns FALSE.

| Key | Behaviour |
|---|---|
| **Attn** | Works even while locked, if connected: send `IAC IP`. |
| **Reset** | `opErr := NONE`, `insert := FALSE`, `lockSystem := FALSE`. X CLOCK stays. |
| **Enter, Clear, PF1-24, PA1-3, SysReq** (also TestReq = SysReq) | `AidKey(aid)` (§13.4) |
| **Tab** | formatted: `cursor := NextUnprotected(cursor)`; otherwise 0 |
| **BackTab** | formatted: `cursor := PrevUnprotected(cursor)`; otherwise 0 |
| **Home** | `cursor := home()` |
| **NewLine** | `a := ((cursor/cols + 1) mod rows) * cols`; if formatted and `protectedAt(a)`, `a := NextUnprotected(a)`; `cursor := a` |
| **Up / Down** | `cursor := (cursor ∓ cols) mod N` |
| **Left / Right** | `cursor := (cursor ∓ 1) mod N` |
| **Insert** | toggle `insert` |
| **Delete** | if `protectedAt(cursor)`: WRONG_PLACE. Otherwise `DeleteAt(cursor)`. |
| **Backspace** | `p := cursor-1`. If `protectedAt(cursor)`, or formatted and `cells[p].isFA`: `cursor := p` only. Otherwise `cursor := p; DeleteAt(p)` (destructive). |
| **EraseEOF** | if `protectedAt(cursor)`: WRONG_PLACE. Otherwise null (ch and ext) from the cursor to `fieldEnd`, then `setMDT(cursor)`. |
| **EraseInput** | formatted: null all unprotected data, reset the unprotected MDTs, `cursor := home()`. Unformatted: clear the buffer, cursor 0. |
| **Dup** | `TypeEBCDIC(0x1C)`. If that succeeded, the screen is formatted and `cells[cursor-1]` is not an FA (no auto-skip happened), `cursor := NextUnprotected(cursor)`. |
| **FieldMark** | `TypeEBCDIC(0x1E)` |
| **CursorSelect** | §13.5 |

```pluscal
procedure DeleteAt(a)
begin
  end := fieldEnd(a);
  for p := a to end-1 do cells[p] := cells[p+1] (ch, ext); end for;
  cells[end].ch := 0x00; cells[end].ext := NONE;
  setMDT(a);
end procedure
```

### 13.4 AID keys

```pluscal
procedure AidKey(aid)
begin
  if ~inputAllowed() then return FALSE; end if;
  if sscp then
    if aid = CLEAR then Erase(FALSE); sscpStart := 0; return TRUE; end if;
    if aid # ENTER then opErr := MINUS_FUNCTION; return FALSE; end if;
  end if;
  if aid = CLEAR then Erase(FALSE); end if;   \* to the DEFAULT size
  insert := FALSE;
  pendingAID := aid;
  lockClock := TRUE;                          \* X CLOCK until the host restores
  Send(ReadModified(aid, all := FALSE));      \* SSCP: ReadSSCP via §10.2 R0
  return TRUE;
end procedure
```

In SSCP-LU mode, Clear sends nothing and does not lock the keyboard.

### 13.5 Cursor Select (selector pen)

```pluscal
procedure CursorSelect()
begin
  p := fieldStart(cursor);
  if p < 0 \/ ~detectable(cells[p].fa) then opErr := WRONG_PLACE; return FALSE; end if;
  d := p + 1;                                 \* the designator character
  case cells[d].ch of
    0x6F '?' -> cells[d].ch := 0x6E '>'; set MDT;    return TRUE;
    0x6E '>' -> cells[d].ch := 0x6F '?'; reset MDT;  return TRUE;
    0x50 '&' -> set MDT; return AidKey(ENTER);
    0x40, 0x00 (blank/null) -> set MDT; return AidKey(SELECT_PEN = 0x7E);
    other    -> opErr := WRONG_PLACE; return FALSE;
  end case;
end procedure
```

### 13.6 MoveCursor(row, col)

This is a pointer or light-pen positioning. It is accepted only when
`0 ≤ row < rows` and `0 ≤ col < cols`. It sets `cursor := row*cols +
col`. It works even while the keyboard is locked, and it sends nothing
to the host.

---

## 14. Screen snapshot (renderer contract)

The UI never touches the internal state directly. It calls `Screen()`,
which takes the lock and returns:

```
STRUCT ScreenState
  rows, cols, cursor, alternate, formatted
  cells: SnapCell[rows*cols]
  lock: LockReason      insert: bool       conn: ConnState
  sscp: bool            alarms: u64 (monotonic; beep when it grows)
  changes: u64          pendingAID: u8     hostError: string
END

STRUCT SnapCell
  char    u8        ; EBCDIC (0 at an FA)
  isFA    bool
  fa      u8        ; own FA if isFA, else the governing field's FA
                    ; (0 on an unformatted screen)
  ext     ExtAttr   ; effective: own SA attrs over the field's attrs
  charExt ExtAttr   ; the cell's own SA/GE attributes only
END
```

The snapshot is built in one pass in buffer order. The pass starts with
the field that wraps around from the end of the buffer, so cells before
the first FA belong to the last field.

**Text rendering rule** (used by `ScreenText`): FA positions, nulls and
cells of non-display fields print as a blank. DUP (0x1C) shows as `*`,
FM (0x1E) as `;`, and any other control character as a blank.

---

## 15. EBCDIC code pages

Supported pages: **37** (default), **500**, **37-bracket**, **273**,
**277**, **278**, **280**, **284**, **285**, **297**, **871** (all
Latin-1 based) and **870** (Latin-2 based). An unknown name falls back
to 37.

Each page is a **bijection** between EBCDIC and the local 8-bit
alphabet. For every page except 870 the local alphabet is ISO-8859-1,
so the local byte equals the Unicode code point. For 870 the local
alphabet is ISO-8859-2, so local bytes pass through an ISO-8859-2 ↔
Unicode table.

**37-bracket** is CP037 with two swaps: EBCDIC 0x4A ↔ 0xBA (`¢` ↔ `[`)
and 0x5A ↔ 0xBB (`!` ↔ `]`).

**Special cases:**

- EBCDIC 0x00 displays as a blank.
- 0x1C (DUP) displays as `*` and 0x1E (FM) as `;`. Both are the same
  byte in every page; the keyboard path passes them as U+001C and
  U+001E.
- A Unicode character not in the page maps to EBCDIC 0x40, and
  TypeChar rejects it, because it does not round-trip.

**CP037 EBCDIC → ISO-8859-1** (row = high nibble, column = low nibble).
The reverse table is its inverse.

```
     x0 x1 x2 x3 x4 x5 x6 x7 x8 x9 xA xB xC xD xE xF
0_ | 00 01 02 03 9C 09 86 7F 97 8D 8E 0B 0C 0D 0E 0F
1_ | 10 11 12 13 9D 85 08 87 18 19 92 8F 1C 1D 1E 1F
2_ | 80 81 82 83 84 0A 17 1B 88 89 8A 8B 8C 05 06 07
3_ | 90 91 16 93 94 95 96 04 98 99 9A 9B 14 15 9E 1A
4_ | 20 A0 E2 E4 E0 E1 E3 E5 E7 F1 A2 2E 3C 28 2B 7C
5_ | 26 E9 EA EB E8 ED EE EF EC DF 21 24 2A 29 3B AC
6_ | 2D 2F C2 C4 C0 C1 C3 C5 C7 D1 A6 2C 25 5F 3E 3F
7_ | F8 C9 CA CB C8 CD CE CF CC 60 3A 23 40 27 3D 22
8_ | D8 61 62 63 64 65 66 67 68 69 AB BB F0 FD FE B1
9_ | B0 6A 6B 6C 6D 6E 6F 70 71 72 AA BA E6 B8 C6 A4
A_ | B5 7E 73 74 75 76 77 78 79 7A A1 BF D0 DD DE AE
B_ | 5E A3 A5 B7 A9 A7 B6 BC BD BE 5B 5D AF A8 B4 D7
C_ | 7B 41 42 43 44 45 46 47 48 49 AD F4 F6 F2 F3 F5
D_ | 7D 4A 4B 4C 4D 4E 4F 50 51 52 B9 FB FC F9 FA FF
E_ | 5C F7 53 54 55 56 57 58 59 5A B2 D4 D6 D2 D3 D5
F_ | 30 31 32 33 34 35 36 37 38 39 B3 DB DC D9 DA 9F
```

The national pages (273 ... 871, 870) are the standard IBM tables. In
ibm3483 they were ported from GNU tn5250's `transmaps.h`; use any
authoritative source for them.

---

## 16. End-to-end test vectors

The vectors below use classic TN3270 and a model 2 terminal. Wire bytes
are hex.

**V1: a form, typing and Enter**

```
host: F5 C3 11 40 40 1D 60 C8 C5 D3 D3 D6 1D 40 13 FF EF
      EW, WCC=C3 (reset reply mode, restore, reset MDT),
      SBA 0, SF prot (60 -> 0x20), "HELLO", SF unprot (40 -> 0x00), IC
state: FA@0 prot, "HELLO"@1..5, FA@6 unprot, cursor = 7, unlocked
op:   TypeChar('A')  -> cell 7 = C1, MDT of FA@6 set, cursor 8
op:   Key(Enter)
us:   7D 40 C8 11 40 C7 C1 FF EF
      AID Enter, cursor 8, SBA 7, 'A'
state: X CLOCK
host: F1 C2 FF EF          (W, WCC=restore)  -> unlocked, pendingAID 60
```

**V2: short read**: `Key(PA1)` sends `6C FF EF` and locks with X CLOCK.

**V3: Clear**: the screen is erased to 24×80 and `6D FF EF` is sent.

**V4: Repeat to Address**: `F5 C3 11 40 40 3C 40 C5 5C 13 FF EF` (RA to
address 5, char `*`) fills cells 0..4 with 0x5C. The IC then puts the
cursor at 5, where the RA stopped.

**V5: numeric lock**: in an unprotected field with FA 0x10,
`TypeChar('A')` returns FALSE and the OIA shows X NUM. Further input is
refused until Reset.

**V6: Program Tab after data**: in `... 1D 40 C1 05 ...` (unprotected
field, the data "A", then PT), the PT follows data, so the rest of the
field after "A" is nulled before the address moves to the next
unprotected field.

**V7: TN3270E response**: host record `00 00 02 00 07 F1 C2` (3270-DATA,
ALWAYS-RESPONSE, seq 7, Write WCC=restore) gets the answer
`02 00 00 00 07 00 FF EF`.

---

## 17. Implementation checklist

1. Write the IAC parser (§2.2) with the 4 KiB subnegotiation and 64 KiB
   record limits.
2. Write option negotiation with change-only replies (§2.3).
3. Write TN3270E negotiation with the fallback, the FUNCTIONS
   counter-offer and the 3-round limit (§3.2).
4. Frame records with IAC doubling in both header and data. Keep a
   per-session outbound sequence counter that starts at 0 (§3.3-3.4).
5. Dispatch records by TN3270E data type, with RESPONSES handling (§4).
6. Accept both local and SNA command codes (§5).
7. Build the WCC pre- and post-actions around the order interpreter
   (§6). Post-actions must run even when the orders stopped early.
8. Implement the order interpreter with the exact PT, RA (do-while) and
   MF rules (§7).
9. Implement field navigation that wraps and skips zero-length fields
   (§8).
10. Implement BIND size negotiation, UNBIND and SSCP-LU (§9).
11. Implement RM/RMA/RB in all three reply modes, with FAs
    graphic-converted (§10).
12. Implement WSF: Read Partition Query/Query List, Erase/Reset, Set
    Reply Mode, Outbound 3270DS (§11), and the byte-exact Query Reply
    (§12).
13. Implement the keyboard lock priority and the host-lock machine
    (§13.1), and every key in §13.3.
14. Expose the snapshot contract (§14), and render it with the display
    rules of Appendix B.
15. Run the vectors in §16 as unit tests.

---

## Appendix A: Not implemented (deliberately)

- Printer sessions, SCS data, the TN3270E SYSREQ function, and the
  ASSOCIATE flow.
- DBCS, partitions other than the implicit partition 0, and 16-bit
  addressing.
- Transparency (XA 0x46) and background colour in rendering. Background
  colour is stored and reported, but the 3483 does not show it.
- Structured fields other than those in §11. They are ignored silently.

---

## Appendix B: Display and keyboard semantics of the IBM 3483

These rules come from the 3483 terminal side (its firmware and font) as
applied by the ibm3483 control unit. They describe what a faithful
renderer should show. The coax encoding that carries them is left out.

### B.1 Colour and highlighting

For each data cell and each FA position, with `fa` = the governing
field attribute and `x` = the effective ExtAttr:

```pluscal
procedure CellLook(fa, x)
begin
  if (fa & 0x0C) = 0x0C then return INVISIBLE; end if;  \* non-display:
                                                        \* black on black
  col := BaseColour(fa);
  if x.fg \in 0xF1..0xF7 then col := x.fg - 0xF0; end if;
  hl := case x.highlight of F1 -> BLINK; F2 -> REVERSE;
                            F4 -> UNDERSCORE; other -> NONE;
  return (col, hl);
end procedure

BaseColour(fa) :=           \* the 3279 base colours
  protected ∧ intensified  -> WHITE (7)
  protected                -> BLUE  (1)
  intensified              -> RED   (2)
  otherwise                -> GREEN (4)
  where protected   := fa & 0x20
        intensified := (fa & 0x0C) = 0x08
```

```
ENUM Colour3279  1 BLUE  2 RED  3 PINK  4 GREEN  5 TURQUOISE
                 6 YELLOW  7 WHITE   (0 = black: used only for non-display)
```

Field-attribute positions show as blanks.

### B.2 Graphic Escape characters

GE characters (charset 0xF1, APL code page 310) are drawn from the
terminal's second font bank, which holds the line-drawing glyphs. Only
these GE code points have a glyph. Every other GE code point shows as
`?`.

```
85 │   A2 ─   C5 ┌   D5 ┐   C4 └   D4 ┘
C6 ├   D6 ┤   C7 ┴   D7 ┬   D3 ┼
```

A character the font cannot show at all also displays as `?`.

### B.3 Screen geometry and the OIA

The status line (OIA) is a separate row outside the presentation space.
The host can never address it. It is drawn in blue and never goes past
column 79. It uses the terminal's own OIA glyphs, buffer codes C0-FF
(the same on the 3483 and the 3472, and the codes oec writes to a real
3483):

| Code | Glyph |
|---|---|
| FC | `4` in a box (ready) |
| FD | underlined `A` (online) |
| FF | a person in a box (my job: an LU-LU session) |
| F6 | the big X (input inhibited) |
| F4 F5 | the clock, left and right half |
| F8, D8 | arrows left and right |
| DB | the operator (a stick figure) |
| F0 | the lightning bolt (communication check) |
| D3 | the insert caret |

Its contents:

| Column | Content | When |
|---|---|---|
| 0-2 | FC FD FF | connected in TN3270 or TN3270E |
| 0-1, 3 | FC FD, then `SSCP` | SSCP-LU mode |
| 8 | X + ` SYSTEM`, clock, ←operator→, operator `NUM`, operator `>`, ` -f`, lightning bolt | according to lockReason (§13.1): System, Clock, WrongPlace, Numeric, TooMuch, MinusFunction, NotConnected |
| 51 | D3 | insert mode |

When `alarms` goes up, sound the alarm once. Erase/Write Alternate to a
different column count reformats the display (for example from 80 to
132 columns on a model 5).

### B.4 The 122-key keyboard

The 3483 uses the IBM 122-key keyboard (scan code set 3). In CUT mode
the firmware passes key codes through, and the control unit gives each
key its 3270 meaning. Shift, Alt and Caps Lock state are kept by the
emulator. Alt combinations are terminal-local and are never sent to the
host. Alt + PA2 opens the terminal's Setup.

| Set-3 code | Key | Shift + key |
|---|---|---|
| 07 0F 17 1F 27 2F 37 3F 47 4F 56 5E | PF1-PF12 | |
| 08 10 18 20 28 30 38 40 48 50 57 5F | PF13-PF24 | |
| 05 | Attn | SysReq |
| 06 | Clear | |
| 04 / 03 / 0B | PA1 / PA2 / PA3 | |
| 83 | Print (local, not sent) | |
| 11 (left Ctrl position) | Reset | |
| 58 (right Ctrl position) | Enter | |
| 5A (large Enter key) | NewLine | |
| 0D | Tab | BackTab |
| 61 / 6A / 63 / 60 | Left / Right / Up / Down | |
| 66 | Backspace | |
| 6E | Home | |
| 67 | Insert | Dup |
| 64 | Delete | |
| 65 | EraseEOF | FieldMark |
| 6D | EraseInput | |

**Key lookup order:**

1. A function bound to (code, shift state).
2. Otherwise the character for that key (shifted, with Caps Lock
   affecting letters only).
3. Otherwise the unshifted function of that key, so that for example
   Shift+Enter still acts as Enter.

A greenfield emulator on a PC keyboard should offer the same functions
under equivalent keys.
