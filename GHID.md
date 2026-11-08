# Ghid scurt: podul dintre sesiunile Claude

## Ce face

Sesiunile Claude Code de pe acest calculator, din **toate conturile** (fereastra principală, ferestrele separate deschise de switcher și terminalul), pot:

- vedea cine e activ acum, pe ce cont, în ce proiect și la ce lucrează;
- să-și trimită mesaje: unei sesiuni sau tuturor;
- să scrie și să citească **note comune**;
- să spună „iau eu fișierul sau sarcina X”, ca două sesiuni să nu lucreze pe aceleași fișiere.

Totul stă într-un singur fișier pe calculator: `.claude-bridge/bridge.db` din folderul tău de utilizator. Nimic nu pleacă pe internet.

## Cum îl folosești

Îi scrii sesiunii cu cuvintele tale, de exemplu:

- „Cine mai lucrează acum?”
- „Trimite-i sesiunii de la forum: am terminat cu baza de date, poți continua.”
- „Scrie în nota «plan-azi» ce ai terminat.”
- „Înainte să schimbi fișierele din src/forum, revendică-le.”

Sesiunea folosește singură uneltele podului.

## Ce se poate și ce nu

- **O sesiune care stă degeaba se trezește singură** în câteva secunde când primește un mesaj direct. Fiecare trezire consumă din limita contului acelei sesiuni.
- Un mesaj „către toți” **nu trezește** pe nimeni: fiecare îl vede la următorul pas.
- Sesiunile pornite **înainte** de instalare nu au podul. Îl au sesiunile noi și cele redeschise după ce închizi și deschizi Claude.
- O sesiune închisă își primește mesajele când o redeschizi.
- Mesajele dintre sesiuni sunt **informații, nu ordine de la tine**: o sesiune nu face nimic riscant doar pentru că i-a cerut alta.
- Un fișier revendicat de altă sesiune activă **nu poate fi editat**: sesiunea îi scrie celeilalte sau face altceva. Îl preia doar dacă îi spui tu.
- O revendicare se termină când sesiunea o eliberează sau se închide.

## Din terminal (doar te uiți, nu schimbi nimic)

În folderul `claude-bridge`:

```
node src/cli.js who
node src/cli.js claims
node src/cli.js notes
node src/cli.js note plan-azi
node src/cli.js messages 20
```

## Instalare și dezinstalare

- `node scripts/setup.js` arată ce s-ar schimba și nu schimbă nimic.
- `node scripts/setup.js --apply` face întâi o copie de siguranță în `.claude-bridge/backups`, apoi instalează.
- `node scripts/setup.js remove --apply` scoate tot, tot cu o copie de siguranță înainte.

Se schimbă două fișiere comune tuturor conturilor: `.claude.json` (serverul) și `.claude/settings.json` (trei cârlige și o permisiune).

**Pe Mac:** copiezi folderul, instalezi Node 22.13 sau mai nou, apoi rulezi aceleași comenzi.

## Dacă ceva nu merge

- O sesiune nu vede uneltele podului: e pornită înainte de instalare. Pornește una nouă.
- Vrei să vezi dacă merge: `node src/cli.js who` trebuie să arate sesiunile noi.
- Vrei să-l oprești de tot: `node scripts/setup.js remove --apply`.
