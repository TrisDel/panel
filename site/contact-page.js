/* The contact page (1.181.0): sends the form without leaving the page, and
 * says how it went; without this script the form posts as it is and the
 * Worker sends the page back with ?said=. */
(function () {
  var SAID = {
    sent: 'Sent. Thank you.',
    not_set_up: 'The form is not set up yet. Try again later.',
    check: 'The check that you are not a robot did not pass. Try again.',
    kind: 'Choose what it is: feedback, a request, or a problem.',
    message: 'Write a message (up to 5,000 characters).',
    email: 'That email address does not look right. Leave it empty if you do not want an answer.',
    too_big: 'That is too long to send.',
    failed: 'It could not be sent just now. Try again later.'
  };
  var form = document.getElementById('form');
  var said = document.getElementById('said');
  var say = function (code) {
    said.textContent = SAID[code] || SAID.failed;
    said.className = 'said' + (code === 'sent' ? ' good' : ' bad');
  };
  var back = new URLSearchParams(location.search).get('said');
  if (back) say(back);
  form.addEventListener('submit', function (e) {
    e.preventDefault();
    var button = form.querySelector('button[type=submit]');
    button.disabled = true;
    said.className = 'said';
    said.textContent = 'Sending\u2026';
    fetch(form.action, { method: 'POST', headers: { Accept: 'application/json' }, body: new URLSearchParams(new FormData(form)) })
      .then(function (r) { return r.json(); })
      .then(function (j) {
        say(j.said);
        if (j.ok) form.reset();
      })
      .catch(function () { say('failed'); })
      .then(function () {
        button.disabled = false;
        if (window.turnstile) window.turnstile.reset();
      });
  });
})();
