//! French text normalization before synthesis. Pocket TTS reads raw text and was trained on
//! words: a digit makes it mumble or loop ("3 pizzas" came out as "pizza" repeated). Every
//! number, time, ordinal and common symbol is written out in words here, so the model never
//! sees a digit.

use num2words::{Lang, Num2Words};
use regex::{Captures, Regex};
use std::sync::LazyLock;

/// Longer digit runs (phone numbers, ids) are read digit by digit.
const MAX_CARDINAL_DIGITS: usize = 15;

const DIGIT_WORDS: [&str; 10] = [
    "zéro", "un", "deux", "trois", "quatre", "cinq", "six", "sept", "huit", "neuf",
];

fn regex(pattern: &str) -> Regex {
    Regex::new(pattern).expect("static pattern")
}

/// `21h`, `21 h`, `21h30`, `21:30`.
static TIME: LazyLock<Regex> =
    LazyLock::new(|| regex(r"\b([0-9]{1,2})(?:\s?[hH]([0-9]{2})?|:([0-9]{2}))\b"));
/// `1er`, `1re`, `1ère`, `2e`, `2ème`, `3eme`.
static ORDINAL: LazyLock<Regex> = LazyLock::new(|| regex(r"\b([0-9]+)(er|re|ère|ème|eme|e)\b"));
/// A currency sign before its amount: `$5`, `€ 20`.
static CURRENCY_FIRST: LazyLock<Regex> =
    LazyLock::new(|| regex(r"([$€£])\s?([0-9]+(?:[.,][0-9]+)?)"));
/// Thousands written with spaces: `1 000`, `12 500 000` (also with no-break spaces).
static GROUPED: LazyLock<Regex> =
    LazyLock::new(|| regex(r"\b[0-9]{1,3}(?:[ \u{a0}\u{202f}][0-9]{3})+\b"));
/// A number, maybe negative or decimal, maybe followed by a unit sign.
static NUMBER: LazyLock<Regex> =
    LazyLock::new(|| regex(r"(^|[\s(\[])?(-)?([0-9]+)(?:[.,]([0-9]+))?(?:\s?(%|€|\$|£|°))?"));
static SPACES: LazyLock<Regex> = LazyLock::new(|| regex(r"\s+"));

fn cardinal(digits: &str, feminine: bool) -> String {
    if digits.len() > MAX_CARDINAL_DIGITS {
        return digit_by_digit(digits);
    }
    if digits.len() > 1 && digits.starts_with('0') {
        // "06", "007": the zeros are said, as in a phone number or a code.
        return decimals(digits);
    }
    if digits.trim_start_matches('0').is_empty() {
        return "zéro".to_string();
    }
    let value: i64 = digits.parse().expect("at most 15 ASCII digits");
    let mut words = Num2Words::new(value).lang(Lang::French).cardinal();
    if feminine {
        words = words.prefer("f");
    }
    words.to_words().unwrap_or_else(|_| digit_by_digit(digits))
}

fn digit_by_digit(digits: &str) -> String {
    digits
        .bytes()
        .map(|b| DIGIT_WORDS[(b - b'0') as usize])
        .collect::<Vec<_>>()
        .join(" ")
}

/// The digits after a decimal comma: leading zeros one by one, then the rest as a number
/// (`05` is "zéro cinq", `25` is "vingt-cinq").
fn decimals(digits: &str) -> String {
    let zeros = digits.len() - digits.trim_start_matches('0').len();
    let mut words: Vec<String> = std::iter::repeat_n("zéro".to_string(), zeros).collect();
    let rest = &digits[zeros..];
    if !rest.is_empty() {
        words.push(cardinal(rest, false));
    }
    words.join(" ")
}

fn ordinal(digits: &str, suffix: &str) -> String {
    match (digits.trim_start_matches('0'), suffix) {
        ("1", "er") => "premier".to_string(),
        ("1", "re" | "ère") => "première".to_string(),
        (number, _) if !number.is_empty() && number.len() <= MAX_CARDINAL_DIGITS => {
            let value: i64 = number.parse().expect("ASCII digits");
            Num2Words::new(value)
                .lang(Lang::French)
                .ordinal()
                .to_words()
                .unwrap_or_else(|_| cardinal(number, false))
        }
        (number, _) => cardinal(number, false),
    }
}

fn unit(sign: &str, plural: bool) -> &'static str {
    match (sign, plural) {
        ("%", _) => "pour cent",
        ("€", true) => "euros",
        ("€", false) => "euro",
        ("$", true) => "dollars",
        ("$", false) => "dollar",
        ("£", true) => "livres",
        ("£", false) => "livre",
        ("°", true) => "degrés",
        ("°", false) => "degré",
        _ => "",
    }
}

/// Does the unit take the plural? French writes "zéro euro", "un euro" and "1,5 euro", and
/// the plural from two on, so only the integer part counts.
fn is_plural(integer: &str) -> bool {
    let digits = integer.trim_start_matches('0');
    // "" is zero; a number too long for u128 is many.
    !digits.is_empty() && digits.parse::<u128>().map_or(true, |n| n >= 2)
}

fn time(caps: &Captures) -> String {
    let hours: u32 = caps[1].parse().expect("one or two digits");
    let minutes = caps.get(2).or(caps.get(3)).map(|m| m.as_str());
    if hours > 24 || minutes.is_some_and(|m| m.parse::<u32>().expect("two digits") >= 60) {
        // Not a time: the number rule reads the digits.
        return caps[0].to_string();
    }
    let hour_word = if hours <= 1 { "heure" } else { "heures" };
    let mut out = format!(" {} {hour_word}", cardinal(&hours.to_string(), true));
    if let Some(minutes) = minutes
        .map(|m| m.parse::<u32>().expect("two digits"))
        .filter(|&m| m > 0)
    {
        out.push(' ');
        out.push_str(&cardinal(&minutes.to_string(), false));
    }
    out.push(' ');
    out
}

fn number(caps: &Captures) -> String {
    let lead = caps.get(1).map_or("", |m| m.as_str());
    let integer = &caps[3];
    let mut words = String::from(lead);
    words.push(' ');
    if caps.get(2).is_some() {
        // A minus sign counts only at the start of a word, not in "10-12" or "covid-19".
        if caps.get(1).is_some() || caps.get(0).is_some_and(|m| m.start() == 0) {
            words.push_str("moins ");
        } else {
            words.push_str("tiret ");
        }
    }
    words.push_str(&cardinal(integer, false));
    if let Some(fraction) = caps.get(4) {
        words.push_str(" virgule ");
        words.push_str(&decimals(fraction.as_str()));
    }
    if let Some(sign) = caps.get(5) {
        words.push(' ');
        words.push_str(unit(sign.as_str(), is_plural(integer)));
    }
    words.push(' ');
    words
}

/// Writes out numbers, times, ordinals and symbols in French words, and collapses spaces.
pub fn normalize(text: &str) -> String {
    let text = TIME.replace_all(text, time);
    let text = ORDINAL.replace_all(&text, |caps: &Captures| {
        format!(" {} ", ordinal(&caps[1], &caps[2]))
    });
    // Thousands are joined first, so that "$1 000" moves its whole amount before the sign.
    let text = GROUPED.replace_all(&text, |caps: &Captures| {
        caps[0]
            .chars()
            .filter(char::is_ascii_digit)
            .collect::<String>()
    });
    let text =
        CURRENCY_FIRST.replace_all(&text, |caps: &Captures| format!("{}{}", &caps[2], &caps[1]));
    let text = NUMBER.replace_all(&text, number);
    let text = text
        .replace('&', " et ")
        .replace('+', " plus ")
        .replace('=', " égale ")
        .replace('@', " arobase ")
        .replace(['%', '°'], " ");
    let text = text
        .replace('€', " euros ")
        .replace('$', " dollars ")
        .replace('£', " livres ");
    let text = SPACES.replace_all(&text, " ");
    // A space a replacement added before a comma, a period or a closing bracket is dropped
    // again; French keeps its space before "!", "?" and ";".
    let mut out = text.trim().to_string();
    for mark in [",", ".", ")", "]"] {
        out = out.replace(&format!(" {mark}"), mark);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::normalize;
    use proptest::prelude::*;

    #[test]
    fn golden() {
        let cases = [
            ("Salut tout le monde !", "Salut tout le monde !"),
            (
                "t'as mangé 3 pizzas et 12 nuggets",
                "t'as mangé trois pizzas et douze nuggets",
            ),
            (
                "Rendez-vous ce soir à 21 h.",
                "Rendez-vous ce soir à vingt et une heures.",
            ),
            ("à 21h30", "à vingt et une heures trente"),
            ("à 1h", "à une heure"),
            ("à 08:05", "à huit heures cinq"),
            ("à 2 heures du matin", "à deux heures du matin"),
            ("le 1er mai", "le premier mai"),
            ("la 1re fois", "la première fois"),
            ("le 2e étage", "le deuxième étage"),
            ("3,5 kilos", "trois virgule cinq kilos"),
            ("3.05", "trois virgule zéro cinq"),
            ("1 000 000 de vues", "un million de vues"),
            ("50%", "cinquante pour cent"),
            ("1 €", "un euro"),
            ("20 €", "vingt euros"),
            ("$5", "cinq dollars"),
            ("il fait -5°", "il fait moins cinq degrés"),
            ("de 10-12 ans", "de dix tiret douze ans"),
            ("mp3", "mp trois"),
            (
                "0612345678901234567",
                "zéro six un deux trois quatre cinq six sept huit neuf zéro un deux trois quatre cinq six sept",
            ),
            ("toi & moi", "toi et moi"),
            ("0 €", "zéro euro"),
            ("1,5 €", "un virgule cinq euro"),
            ("$1 000", "mille dollars"),
            ("€ 20 000", "vingt mille euros"),
            (
                "06 12 34 56 78",
                "zéro six douze trente-quatre cinquante-six soixante-dix-huit",
            ),
            ("code 007", "code zéro zéro sept"),
        ];
        for (input, expected) in cases {
            assert_eq!(normalize(input), expected, "input: {input:?}");
        }
    }

    proptest! {
        #[test]
        fn never_leaves_a_digit(text in "\\PC{0,80}") {
            let out = normalize(&text);
            prop_assert!(!out.chars().any(|c| c.is_ascii_digit()), "{text:?} -> {out:?}");
        }

        #[test]
        fn is_idempotent(text in "\\PC{0,80}") {
            let once = normalize(&text);
            prop_assert_eq!(normalize(&once), once.clone());
        }

        #[test]
        fn numbers_in_sentences_are_read(n in 0u64..10_000_000_000, word in "[a-z]{1,8}") {
            let out = normalize(&format!("il y a {n} {word}"));
            prop_assert!(!out.chars().any(|c| c.is_ascii_digit()), "{n} -> {out:?}");
        }
    }
}
