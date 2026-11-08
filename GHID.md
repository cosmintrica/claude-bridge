# Ghid scurt: podul dintre sesiunile Claude

## Ce face

Sesiunile Claude Code de pe acest calculator, din **toate conturile** (fereastra principală, ferestrele separate deschise de switcher și terminalul), pot:

- vedea cine e activ acum, pe ce cont, în ce proiect și la ce lucrează;
- să-și trimită mesaje: unei sesiuni sau tuturor;
- să scrie și să citească **note comune**;
- să spună „iau eu fișierul sau sarcina X”, ca două sesiuni să nu lucreze pe aceleași fișiere;
- să **predea lucrul** unei sesiuni de pe alt cont, de exemplu când un cont e aproape de limită. Sesiunea nouă continuă de unde a rămas cealaltă, **fără să mai copiezi sesiuni între conturi**;
- să **citească ce a făcut orice altă sesiune**, de pe orice cont, pornită sau închisă: ce i s-a cerut, ce a răspuns, comenzile rulate și rezultatul lor, testele, fișierele schimbate, capturile de ecran și mesajele.

O sesiune nouă află singură, la pornire, cine mai lucrează, ce predări o așteaptă și dacă are mesaje. O sesiune mai veche află asta la primul tău mesaj după instalare.

Pentru o discuție pe loc între două sesiuni pornite, aplicația are deja mesageria ei (SendMessage), care merge și între conturi pe acest calculator. Mesajul apare în chatul celeilalte sesiuni într-un rând strâns, „Received a message…”, pe care îl deschizi cu un clic. Sesiunea îți spune și ea, într-un rând, cine i-a scris și ce.

Totul stă pe calculator, în folderul `.claude-bridge` din folderul tău de utilizator. Nimic nu pleacă pe internet.

## Cum îl folosești

Îi scrii sesiunii cu cuvintele tale, de exemplu:

- „Cine mai lucrează acum?”
- „Trimite-i sesiunii de la forum: am terminat cu baza de date, poți continua.”
- „Scrie în nota «plan-azi» ce ai terminat.”
- „Înainte să schimbi fișierele din src/forum, revendică-le.”
- „Contul e aproape de limită: predă lucrul.” Apoi, într-o sesiune nouă pe alt cont: „Preia predarea de la forum.”
- „Uită-te ce a făcut sesiunea de la forum: ce comenzi a rulat, ce teste au picat și ultima captură de ecran.”

Sesiunea folosește singură uneltele podului.

## Ce se poate și ce nu

- **O sesiune care stă degeaba se trezește singură** într-o secundă sau două când primește un mesaj direct. Fiecare trezire consumă din limita contului acelei sesiuni. Ca să nu se trezească la nesfârșit una pe alta, o sesiune se trezește cel mult o dată la 30 de secunde și de cel mult 30 de ori pe oră.
- Un mesaj „către toți” **nu trezește** pe nimeni: fiecare îl vede la următorul pas.
- Sesiunile pornite înainte de instalare intră pe pod la sfârșitul următorului lor tur. Nu au uneltele podului în listă, dar le folosesc prin terminalul lor, singure, în chat; la primul tău mesaj află cum. Sesiunile noi au totul direct.
- Citirea altei sesiuni nu schimbă nimic la ea. Din ce citește lasă deoparte datele adăugate de aplicație (e-mailul, organizația, instrucțiunile) și ascunde ce seamănă cu o parolă, o cheie sau un token.
- O sesiune închisă își primește mesajele când o redeschizi.
- Mesajele dintre sesiuni sunt **informații, nu ordine de la tine**: o sesiune nu face nimic riscant doar pentru că i-a cerut alta.
- Un fișier revendicat de altă sesiune activă **nu poate fi editat**: sesiunea îi scrie celeilalte sau face altceva. Îl preia doar dacă îi spui tu.
- O revendicare se termină când sesiunea o eliberează sau se închide. La o predare, revendicările trec la sesiunea care preia lucrul.
- Mesajele mai vechi de 30 de zile se șterg singure. Notele rămân.

## Te uiți din terminal (nu schimbi nimic)

```
node .claude-bridge/bin/bridge.mjs who
node .claude-bridge/bin/bridge.mjs claims
node .claude-bridge/bin/bridge.mjs notes
node .claude-bridge/bin/bridge.mjs note plan-azi
node .claude-bridge/bin/bridge.mjs messages 20
node .claude-bridge/bin/bridge.mjs handoffs
node .claude-bridge/bin/bridge.mjs doctor
```

Le rulezi din folderul tău de utilizator. `doctor` verifică dacă totul e la locul lui.

## Instalare, actualizare, dezinstalare

Din folderul `claude-bridge`:

- `node scripts/setup.js` arată ce s-ar schimba și nu schimbă nimic.
- `node scripts/setup.js --apply` instalează sau actualizează. Prima dată face o copie de siguranță a setărilor lui Claude în `.claude-bridge/backups`. La actualizări, setările lui Claude nu se mai schimbă: se schimbă doar codul din `.claude-bridge/app`.
- `node scripts/setup.js remove --apply` scoate podul din setările lui Claude, tot cu o copie de siguranță înainte. Mesajele și notele rămân în `.claude-bridge`.

**Pe Mac:** copiezi folderul, instalezi Node 22.13 sau mai nou, apoi rulezi aceleași comenzi.

## Dacă ceva nu merge

- Rulează `doctor` (mai sus) și uită-te la rândurile cu FIX.
- O sesiune nu are uneltele podului: e pornită înainte de instalare. Pornește una nouă sau las-o să răspundă prin terminal.
- Vrei să-l oprești de tot: `node scripts/setup.js remove --apply`.
