// Queue clicks while the tracker loads. Previews never send events.
window.plausible = window.plausible || function () {
  (plausible.q = plausible.q || []).push(arguments);
};
if (location.hostname === 'getscribe.dev' || location.hostname === 'www.getscribe.dev') {
  plausible.init = plausible.init || function (options) { plausible.o = options || {}; };
  plausible.init();
  window.addEventListener('load', () => {
    const script = document.createElement('script');
    script.src = 'https://plausible.io/js/pa-SplqFtwNmkspNbht9wwlS.js';
    document.head.appendChild(script);
  });
}
