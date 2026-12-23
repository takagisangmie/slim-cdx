//! Changes are scoped to interactive use. Child commands run in cooked mode.
use std::io::{self, Write};
use windows_sys::Win32::System::Console::*;

pub(crate) struct Console {
    input_cp: u32,
    output_cp: u32,
    modes: Vec<(u32, u32)>,
}

fn mode(id: u32) -> Option<u32> {
    let mut value = 0;
    // SAFETY: GetStdHandle returns a borrowed handle. Redirected streams
    // simply fail GetConsoleMode and are left untouched.
    unsafe { (GetConsoleMode(GetStdHandle(id), &mut value) != 0).then_some(value) }
}

fn set_mode(id: u32, value: u32) -> bool {
    // SAFETY: no ownership transfer; the console validates the flags.
    unsafe { SetConsoleMode(GetStdHandle(id), value) != 0 }
}

impl Console {
    pub(crate) fn enter() -> Self {
        let modes = [STD_INPUT_HANDLE, STD_OUTPUT_HANDLE, STD_ERROR_HANDLE]
            .into_iter()
            .filter_map(|id| mode(id).map(|m| (id, m)))
            .collect::<Vec<_>>();
        // SAFETY: these APIs take only numeric code pages.
        unsafe {
            let input_cp = GetConsoleCP();
            let output_cp = GetConsoleOutputCP();
            if input_cp != 0 {
                SetConsoleCP(65001);
            }
            if output_cp != 0 {
                SetConsoleOutputCP(65001);
            }
            for &(id, old) in &modes {
                if id != STD_INPUT_HANDLE {
                    set_mode(
                        id,
                        old | ENABLE_PROCESSED_OUTPUT | ENABLE_VIRTUAL_TERMINAL_PROCESSING,
                    );
                }
            }
            Self {
                input_cp,
                output_cp,
                modes,
            }
        }
    }
}

impl Drop for Console {
    fn drop(&mut self) {
        for &(id, old) in self.modes.iter().rev() {
            set_mode(id, old);
        }
        // SAFETY: restore only code pages obtained from this console.
        unsafe {
            if self.input_cp != 0 {
                SetConsoleCP(self.input_cp);
            }
            if self.output_cp != 0 {
                SetConsoleOutputCP(self.output_cp);
            }
        }
    }
}

struct InputMode(u32);

/// Treat Ctrl+C as input while a turn is live. A processed console event
/// would also be delivered to the parent shell and other attached processes.
pub(crate) struct TurnInput(Option<u32>);

impl TurnInput {
    pub(crate) fn enter() -> Self {
        Self(mode(STD_INPUT_HANDLE).filter(|old| {
            set_mode(
                STD_INPUT_HANDLE,
                old & !(ENABLE_LINE_INPUT | ENABLE_ECHO_INPUT | ENABLE_PROCESSED_INPUT),
            )
        }))
    }

    pub(crate) async fn interrupted(&self) {
        loop {
            if self.0.is_some() && take_interrupt() {
                return;
            }
            tokio::time::sleep(std::time::Duration::from_millis(40)).await;
        }
    }
}

impl Drop for TurnInput {
    fn drop(&mut self) {
        if let Some(old) = self.0 {
            set_mode(STD_INPUT_HANDLE, old);
        }
    }
}

fn take_interrupt() -> bool {
    let mut events = [INPUT_RECORD::default(); 256];
    let mut count = 0;
    // SAFETY: read only initialized records and consume through Ctrl+C.
    // Leave type-ahead untouched when the user has not interrupted.
    unsafe {
        let input = GetStdHandle(STD_INPUT_HANDLE);
        if PeekConsoleInputW(input, events.as_mut_ptr(), events.len() as u32, &mut count) == 0 {
            return false;
        }
        let Some(index) = events[..count as usize].iter().position(|e| {
            e.EventType as u32 == KEY_EVENT
                && e.Event.KeyEvent.bKeyDown != 0
                && e.Event.KeyEvent.uChar.UnicodeChar == 3
        }) else {
            return false;
        };
        ReadConsoleInputW(input, events.as_mut_ptr(), index as u32 + 1, &mut count) != 0
    }
}

impl Drop for InputMode {
    fn drop(&mut self) {
        set_mode(STD_INPUT_HANDLE, self.0);
        let _ = io::stdout().write_all(b"\x1b[?2004l");
        let _ = io::stdout().flush();
    }
}

fn read_unit() -> io::Result<u16> {
    let mut unit = 0u16;
    let mut n = 0;
    // SAFETY: one writable UTF-16 code unit, plus the count out-parameter.
    let result = unsafe {
        ReadConsoleW(
            GetStdHandle(STD_INPUT_HANDLE),
            (&raw mut unit).cast(),
            1,
            &mut n,
            std::ptr::null(),
        )
    };
    if result == 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(if n == 0 { 4 } else { unit })
}

fn read_char() -> io::Result<char> {
    let unit = read_unit()?;
    if (0xd800..=0xdbff).contains(&unit) {
        let pair = [unit, read_unit()?];
        Ok(char::decode_utf16(pair)
            .next()
            .unwrap()
            .unwrap_or(char::REPLACEMENT_CHARACTER))
    } else {
        Ok(char::from_u32(unit.into()).unwrap_or(char::REPLACEMENT_CHARACTER))
    }
}

fn display(s: &str) -> String {
    s.replace('\n', " ↵ ").replace('\t', "    ")
}

// Some ConPTY versions consume the bracketed-paste delimiters themselves.
// Keep an input burst together instead of submitting each CR as a separate
// prompt (or accidentally feeding its next line to an approval question).
fn more_typed_input() -> bool {
    let mut events = [INPUT_RECORD::default(); 32];
    let mut count = 0;
    // SAFETY: the buffer holds exactly the advertised number of records;
    // only inspect the KeyEvent union field for KEY_EVENT records.
    unsafe {
        if PeekConsoleInputW(
            GetStdHandle(STD_INPUT_HANDLE),
            events.as_mut_ptr(),
            events.len() as u32,
            &mut count,
        ) == 0
        {
            return false;
        }
        events[..count as usize].iter().any(|e| {
            e.EventType as u32 == KEY_EVENT
                && e.Event.KeyEvent.bKeyDown != 0
                && e.Event.KeyEvent.uChar.UnicodeChar != 0
        })
    }
}

/// No stdin lock or reader survives a submission. In particular the app-server
/// can synchronously ask for approval before the next main-loop iteration.
pub(crate) fn read_line(prompt: &str) -> io::Result<Option<String>> {
    let Some(previous) = mode(STD_INPUT_HANDLE) else {
        return super::interactive::cooked_line(prompt);
    };
    let raw = (previous & !(ENABLE_LINE_INPUT | ENABLE_ECHO_INPUT | ENABLE_PROCESSED_INPUT))
        | ENABLE_VIRTUAL_TERMINAL_INPUT;
    if !mode(STD_OUTPUT_HANDLE).is_some_and(|m| m & ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0)
        || !set_mode(STD_INPUT_HANDLE, raw)
    {
        return super::interactive::cooked_line(prompt);
    }
    let _guard = InputMode(previous);
    let mut out = io::stdout();
    write!(out, "\x1b[?2004h{prompt}")?;
    out.flush()?;
    let mut line = String::new();
    let mut pos = 0;
    let mut escape = String::new();
    let mut paste = false;
    let mut cr = false;
    loop {
        let c = read_char()?;
        if !paste && cr && c == '\n' {
            cr = false;
            continue;
        }
        if !paste {
            cr = false;
        }
        if c == '\x03' || (!paste && (c == '\x04' || c == '\x1a')) {
            writeln!(out)?;
            return Ok(None);
        }
        if c == '\x1b' {
            escape = String::from("\x1b");
            continue;
        }
        let mut redraw = false;
        if !escape.is_empty() {
            escape.push(c);
            if escape == "\x1b[" || (escape.len() < 16 && (c.is_ascii_digit() || c == ';')) {
                continue;
            }
            let seq = std::mem::take(&mut escape);
            match seq.as_str() {
                "\x1b[200~" => paste = true,
                "\x1b[201~" => {
                    paste = false;
                    cr = false;
                }
                _ if paste => {}
                "\x1b[D" => pos = line[..pos].char_indices().next_back().map_or(0, |(i, _)| i),
                "\x1b[C" => pos += line[pos..].chars().next().map_or(0, char::len_utf8),
                "\x1b[H" => pos = 0,
                "\x1b[F" => pos = line.len(),
                "\x1b[3~" if pos < line.len() => {
                    line.remove(pos);
                }
                _ => continue,
            }
            redraw = !paste;
        } else if paste {
            if c == '\r' || (c == '\n' && !cr) {
                line.insert(pos, '\n');
                pos += 1;
            } else if !c.is_control() || c == '\t' {
                line.insert(pos, c);
                pos += c.len_utf8();
            }
            cr = c == '\r';
        } else if c == '\r' && !line.ends_with('\\') && !more_typed_input() {
            writeln!(out)?;
            return Ok(Some(line));
        } else if c == '\x08' || c == '\x7f' {
            if let Some((i, _)) = line[..pos].char_indices().next_back() {
                line.remove(i);
                pos = i;
                redraw = true;
            }
        } else if c == '\n' || c == '\r' {
            cr = c == '\r';
            if cr && line.ends_with('\\') {
                line.pop();
                pos = line.len();
            }
            line.insert(pos, '\n');
            pos += 1;
            redraw = true;
        } else if !c.is_control() {
            redraw = pos != line.len();
            line.insert(pos, c);
            pos += c.len_utf8();
            if !redraw {
                write!(out, "{c}")?;
            }
        }
        if redraw {
            write!(
                out,
                "\r\x1b[2K{prompt}{}\x1b[s{}\x1b[u",
                display(&line[..pos]),
                display(&line[pos..])
            )?;
        }
        out.flush()?;
    }
}
